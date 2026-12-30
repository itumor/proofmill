package afterwards

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["runbook"] = command.Command{Help: "check a file with approved recovery steps and print them, and run none: runbook <file> [kind]", Run: runbook}
}

// runbookKinds are the kinds of signal that a target of after_merge can have.
var runbookKinds = []string{"pipeline", "http", "argocd", "terraform_state"}

// runbookSteps holds every step that a runbook may name. None of them deletes anything.
var runbookSteps = map[string]string{
	"rerun_pipeline":   "run the failed pipeline once more",
	"restart_service":  "restart the service, with the same release",
	"pause_rollout":    "stop the rollout where it is",
	"previous_release": "put the release before this one back",
	"draft_revert":     "draft a request that reverts the merge",
	"notify_person":    "tell the person on call",
}

// runbookEntry is a plain list of words on purpose: a step has no arguments that could hold a command.
type runbookEntry struct {
	Name     string
	Kind     string
	Approver string
	Steps    []string
}

func runbook(_ context.Context, _ command.Env, args []string) error {
	if len(args) == 0 {
		return errors.New("runbook needs a file: runbook <file> [kind]")
	}
	if len(args) > 2 {
		return fmt.Errorf("runbook does not know %q: runbook <file> [kind]", args[2])
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	entries, err := parseRunbook(b)
	if err != nil {
		return fmt.Errorf("runbook %s is refused: %w", args[0], err)
	}
	if len(args) == 2 {
		kind := args[1]
		if !slices.Contains(runbookKinds, kind) {
			return fmt.Errorf("there is no signal kind %q, only %s", kind, strings.Join(runbookKinds, ", "))
		}
		entries = slices.DeleteFunc(entries, func(e runbookEntry) bool { return e.Kind != kind })
		if len(entries) == 0 {
			return fmt.Errorf("runbook %s has no entry for the kind %s", args[0], kind)
		}
	}
	return printRunbook(os.Stdout, entries)
}

func printRunbook(w io.Writer, entries []runbookEntry) error {
	var out strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&out, "%s: %s, approved by %s\n", e.Kind, e.Name, e.Approver)
		for i, s := range e.Steps {
			fmt.Fprintf(&out, "  %d. %s: %s\n", i+1, s, runbookSteps[s])
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
}

// parseRunbook reads all entries or none: one bad entry refuses the whole file.
func parseRunbook(b []byte) ([]runbookEntry, error) {
	var nodes []yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&nodes); err != nil && err != io.EOF {
		return nil, fmt.Errorf("it is not a list of entries: %w", err)
	}
	if len(nodes) == 0 {
		return nil, errors.New("it holds no entry")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("it holds more than one document")
	}
	var entries []runbookEntry
	seen := map[string]bool{}
	for i := range nodes {
		e, err := parseEntry(&nodes[i])
		if err == nil && seen[e.Name] {
			err = errors.New("another entry has the same name")
		}
		if err != nil {
			label := fmt.Sprintf("entry %d", i+1)
			if e.Name != "" {
				label += fmt.Sprintf(" %q", e.Name)
			}
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		seen[e.Name] = true
		entries = append(entries, e)
	}
	return entries, nil
}

// parseEntry walks the fields itself, because the errors of the decoder cannot name the entry. With an
// error it still returns the name, when there is one.
func parseEntry(n *yaml.Node) (runbookEntry, error) {
	var e runbookEntry
	if n.Kind != yaml.MappingNode {
		return e, errors.New("it is not a set of fields")
	}
	fields := map[string]*yaml.Node{}
	var problem error
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		switch {
		case problem != nil:
		case !slices.Contains([]string{"name", "kind", "approver", "steps"}, key):
			problem = fmt.Errorf("the field %q is unknown", key)
		case fields[key] != nil:
			problem = fmt.Errorf("the field %q stands there twice", key)
		}
		if fields[key] == nil {
			fields[key] = n.Content[i+1]
		}
	}
	var err error
	if e.Name, err = runbookText(fields, "name"); err != nil {
		return e, err
	}
	if problem != nil {
		return e, problem
	}
	if e.Approver, err = runbookText(fields, "approver"); err != nil {
		return e, err
	}
	if e.Kind, err = runbookText(fields, "kind"); err != nil {
		return e, err
	}
	if !slices.Contains(runbookKinds, e.Kind) {
		return e, fmt.Errorf("there is no signal kind %q, only %s", e.Kind, strings.Join(runbookKinds, ", "))
	}
	steps := fields["steps"]
	if steps == nil || steps.Kind != yaml.SequenceNode || len(steps.Content) == 0 {
		return e, errors.New("steps must be a list with at least one step")
	}
	for i, s := range steps.Content {
		if err := checkStep(s); err != nil {
			return e, fmt.Errorf("step %d %w", i+1, err)
		}
		e.Steps = append(e.Steps, s.Value)
	}
	return e, nil
}

// runbookText reads a field that a person has to fill in. It is printed later, so it must not hold a
// line break or a control character.
func runbookText(fields map[string]*yaml.Node, key string) (string, error) {
	n := fields[key]
	if n == nil {
		return "", fmt.Errorf("%s is missing", key)
	}
	if n.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("%s must be plain text", key)
	}
	v := strings.TrimSpace(n.Value)
	if v == "" || n.ShortTag() == "!!null" {
		return "", fmt.Errorf("%s is missing", key)
	}
	if strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", fmt.Errorf("%s holds a character that cannot be printed", key)
	}
	return v, nil
}

func checkStep(n *yaml.Node) error {
	name := n.Value
	switch n.Kind {
	case yaml.ScalarNode:
		if _, ok := runbookSteps[name]; ok {
			return nil
		}
	case yaml.MappingNode: // such as "shell: ./fix.sh"; the reason leaves the value out
		var keys []string
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if key == "kind" && n.Content[i+1].Kind == yaml.ScalarNode {
				key = n.Content[i+1].Value
			}
			keys = append(keys, key)
		}
		name = strings.Join(keys, ", ")
	default:
		return errors.New("is not one plain word")
	}
	if why := forbidden(name); why != "" {
		return fmt.Errorf("%q is refused: %s", name, why)
	}
	return fmt.Errorf("%q is not allowed, only one of these words: %s", name, strings.Join(slices.Sorted(maps.Keys(runbookSteps)), ", "))
}

// forbidden gives the reason for a step that will never be allowed. It only makes the message better:
// what is not in runbookSteps is refused in any case.
func forbidden(step string) string {
	words := strings.FieldsFunc(strings.ToLower(step), func(r rune) bool { return !unicode.IsLetter(r) })
	has := func(any ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(any, w) })
	}
	switch {
	case has("delete", "rm"):
		return "a runbook may not delete data"
	case has("force") && has("push"), has("forcepush"):
		return "a runbook may not force push"
	case has("destroy"):
		return "a runbook may not destroy anything"
	case has("drop"):
		return "a runbook may not drop anything"
	case has("shell", "sh", "bash", "command", "cmd", "exec", "script", "run"):
		return "a runbook may not hold a shell command"
	}
	return ""
}
