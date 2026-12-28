// Package intake connects trackers (feature 1).
package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
)

func init() {
	config.Trackers = append(config.Trackers, "file")
	ports.Register("intake", "builtin", newIntake)
}

func newIntake(e ports.Env) (ports.Intake, error) {
	conn := e.Config.Connections[e.Route.From.Connection]
	switch conn.Type {
	case "file":
		return newFiles(e, conn)
	}
	return nil, fmt.Errorf("no tracker of type %s", conn.Type)
}

// ticketFile is the format of one file in a connection of type file.
type ticketFile struct {
	Key    string   `yaml:"key"`
	Title  string   `yaml:"title"`
	Body   string   `yaml:"body"`
	Author string   `yaml:"author"`
	Labels []string `yaml:"labels"`
	Plan   *struct {
		Scope            string           `yaml:"scope"`
		Files            []string         `yaml:"files"`
		RiskClass        string           `yaml:"risk_class"`
		AcceptanceChecks []contract.Check `yaml:"acceptance_checks"`
		ExpectedResult   string           `yaml:"expected_result"`
	} `yaml:"plan"`

	file string
}

type files struct {
	repo    string
	tickets map[string]ticketFile
}

var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func newFiles(e ports.Env, conn config.Connection) (*files, error) {
	dir := conn.Path
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Config.Dir, dir)
	}
	list, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	f := &files{repo: e.Route.To.Repos[0], tickets: map[string]ticketFile{}}
	for _, name := range list {
		t, err := readTicket(name)
		if err == nil && f.tickets[t.Key].Key != "" {
			err = fmt.Errorf("ticket %s exists twice", t.Key)
		}
		if err != nil {
			// One bad file must not stop the others, but it must leave a trace.
			if err := e.Record("ticket.refused", filepath.Base(name), map[string]string{"reason": err.Error()}); err != nil {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "ticket file %s refused: %v\n", filepath.Base(name), err)
			continue
		}
		if !slices.ContainsFunc(e.Route.From.Labels, func(l string) bool { return !slices.Contains(t.Labels, l) }) {
			f.tickets[t.Key] = t
		}
	}
	return f, nil
}

func readTicket(file string) (ticketFile, error) {
	t := ticketFile{file: filepath.Base(file)}
	b, err := os.ReadFile(file)
	if err != nil {
		return t, err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return t, err
	}
	if !validKey.MatchString(t.Key) {
		return t, fmt.Errorf("ticket key %q is not usable as a branch name", t.Key)
	}
	return t, nil
}

func (f *files) Workflow(dir string) (map[string]any, error) {
	issues := []map[string]any{}
	for _, t := range f.tickets {
		issues = append(issues, map[string]any{"id": t.Key, "identifier": t.Key, "title": t.Title,
			"description": t.Body, "state": "To Do", "labels": t.Labels, "url": "file:" + t.file})
	}
	b, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	list := filepath.Join(dir, "issues.json")
	return map[string]any{
		"tracker": map[string]any{"kind": "file", "active_states": []string{"To Do"}, "terminal_states": []string{"Done"}, "handoff_state": "Review"},
		"file":    map[string]any{"path": list},
	}, os.WriteFile(list, b, 0o600)
}

func (f *files) Ticket(_ context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, ok := f.tickets[issue.Identifier]
	if !ok {
		return contract.Ticket{}, nil, fmt.Errorf("no ticket %s", issue.Identifier)
	}
	out := contract.Ticket{Key: t.Key, Title: t.Title, Body: t.Body, Author: t.Author, URL: "file:" + t.file, Labels: t.Labels}
	if t.Plan == nil {
		return out, nil, nil
	}
	return out, &contract.Plan{Scope: t.Plan.Scope, Changes: []contract.Change{{Repo: f.repo, Files: t.Plan.Files}},
		RiskClass: t.Plan.RiskClass, AcceptanceChecks: t.Plan.AcceptanceChecks, ExpectedResult: t.Plan.ExpectedResult}, nil
}
