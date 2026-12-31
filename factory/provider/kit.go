package provider

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/scratch"
)

//go:embed guide.md
var guide string

func init() {
	command.All["kit"] = command.Command{Help: "write a provider: guide | contract <port> | run <port> <verb> <input.json> <command> | check <port> <command>", Run: kit}
}

func kit(ctx context.Context, e command.Env, args []string) error {
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	program := func(from int) (*Program, error) {
		if len(args) <= from {
			return nil, errors.New("a command is missing, see: proofmill kit guide")
		}
		settings := e.Config.Feature(arg(1)).Settings
		return Parse(".", strings.TrimPrefix(strings.Join(args[from:], " "), "exec:"), settings)
	}
	schema, err := proofmill.Contracts.ReadFile("contracts/" + arg(1) + ".json")
	if err != nil && (arg(0) == "contract" || arg(0) == "run") {
		var names []string
		list, _ := proofmill.Contracts.ReadDir("contracts")
		for _, f := range list {
			names = append(names, strings.TrimSuffix(f.Name(), ".json"))
		}
		return fmt.Errorf("no contract %q, there are: %s", arg(1), strings.Join(names, ", "))
	}
	switch arg(0) {
	case "guide":
		fmt.Print(guide)
		return nil
	case "contract":
		fmt.Print(string(schema))
		return nil
	case "run":
		var c struct {
			Defs map[string]any `json:"$defs"`
		}
		if err := json.Unmarshal(schema, &c); err != nil {
			return err
		}
		if c.Defs[arg(2)+".in"] == nil {
			var verbs []string
			for _, d := range slices.Sorted(maps.Keys(c.Defs)) {
				if verb, ok := strings.CutSuffix(d, ".in"); ok {
					verbs = append(verbs, verb)
				}
			}
			return fmt.Errorf("the port %s has no verb %q, there are: %s", arg(1), arg(2), strings.Join(verbs, ", "))
		}
		p, err := program(4)
		if err != nil {
			return err
		}
		var b []byte
		if arg(3) == "-" {
			b, err = io.ReadAll(os.Stdin)
		} else {
			b, err = os.ReadFile(arg(3))
		}
		if err != nil {
			return err
		}
		var in any
		if err := json.Unmarshal(b, &in); err != nil {
			return fmt.Errorf("%s: %w", arg(3), err)
		}
		var out json.RawMessage
		if err := p.Call(ctx, arg(1), arg(2), Key(arg(1), arg(2), in), in, &out); err != nil {
			return err
		}
		fmt.Println(string(out))
		return nil
	case "check":
		p, err := program(2)
		if err != nil {
			return err
		}
		return Check(ctx, p, arg(1), os.Stdout)
	}
	return errors.New("usage: proofmill kit guide | contract <port> | run <port> <verb> <input.json> <command> | check <port> <command>")
}

var (
	samplePlan = contract.Plan{Scope: "Multiply instead of add", RiskClass: "code", ExpectedResult: "sh test.sh passes",
		Changes: []contract.Change{{Repo: "team/app", Files: []string{"times.sh"}}}, AcceptanceChecks: []contract.Check{{Name: "unit test", Command: "sh test.sh"}}}
	sampleTicket = contract.Ticket{Key: "KIT-1", Title: "times.sh gives a wrong result", Body: "3 times 4 should be 12.", Author: "kit", URL: "https://example.com/KIT-1"}
)

const (
	sampleCommit = "0123456789abcdef0123456789abcdef01234567"
	sampleHash   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	samplePatch  = "diff --git a/times.sh b/times.sh\n--- a/times.sh\n+++ b/times.sh\n@@ -1,2 +1,2 @@\n #!/bin/sh\n-echo $(($1 + $2))\n+echo $(($1 * $2))\n"
)

type step struct {
	verb string
	in   any
}

// samples holds one valid input for each verb. A job port has only start; status and cancel follow.
func samples(archive string) map[string][]step {
	limits := contract.Limits{CPU: 1, MemoryMB: 256, TimeoutS: 60, USD: 1}
	conn := map[string]any{"connection": "forge", "repo": "team/app"}
	with := func(more map[string]any) map[string]any {
		m := maps.Clone(conn)
		maps.Copy(m, more)
		return m
	}
	return map[string][]step{
		"intake":        {{"poll", map[string]any{"connection": "tickets", "labels": []string{"factory"}}}, {"report", map[string]any{"connection": "tickets", "ticket_key": "KIT-1", "state": "Review"}}},
		"plan":          {{"start", map[string]any{"ticket": sampleTicket, "repos": []string{"team/app"}, "lessons": []string{"Run sh test.sh."}, "model_role": "writer"}}},
		"scheduler":     {{"pick", map[string]any{"queued": []any{map[string]any{"job": "KIT-1", "areas": []string{"team/app:web/"}}}, "running": []any{}, "parallel": 1}}, {"acquire", map[string]any{"area": "team/app:web/", "job": "KIT-1", "ttl_s": 60}}},
		"sandbox":       {{"start", map[string]any{"image": "alpine:3.25", "source_archive": archive, "plan": samplePlan, "command": []string{"sh", "-c", "sed -i 's/+/*/' times.sh"}, "limits": limits}}},
		"request":       {{"open", with(map[string]any{"base": "main", "branch": "proofmill/KIT-1", "title": "KIT-1", "body": "text", "patch_sha256": sampleHash, "evidence": []any{}})}, {"state", with(map[string]any{"id": "1"})}, {"merge", with(map[string]any{"id": "1", "expected_head": sampleCommit})}},
		"tests":         {{"start", map[string]any{"source_archive": archive, "patch": samplePatch, "commands": []string{"sh test.sh"}, "restore_paths": []string{"test.sh"}}}},
		"review_agent":  {{"start", map[string]any{"ticket": sampleTicket, "diff": samplePatch, "model_role": "reviewer", "writer_model": "kit/writer"}}},
		"deeper_checks": {{"start", map[string]any{"source_archive": archive, "patch": samplePatch, "packs": []string{}, "checks_ref": sampleCommit}}},
		"after_merge":   {{"watch", map[string]any{"repo": "team/app", "commit": sampleCommit, "targets": []any{map[string]any{"kind": "http", "ref": "http://127.0.0.1:9/"}}}}, {"draft_revert", map[string]any{"repo": "team/app", "commit": sampleCommit, "reason": "health check failed", "infrastructure": false}}},
		"memory":        {{"recall", map[string]any{"repo": "team/app", "ticket": sampleTicket}}, {"propose", map[string]any{"repo": "team/app", "job": "KIT-1", "text": "Run sh test.sh."}}, {"judge", map[string]any{"path": "lessons/team/app/a.md", "with": []bool{true, true, true}, "without": []bool{false, false, false}}}},
		"gates":         {{"authorize", map[string]any{"actor": "kit", "role": "operator", "action": "start", "job": "KIT-1", "risk_class": "code"}}},
		"audit":         {{"append", map[string]any{"at": "2026-01-02T03:04:05Z", "actor": "kit", "action": "test", "job": "KIT-1", "detail": map[string]any{}}}, {"checkpoint", map[string]any{}}, {"verify", map[string]any{"seq": 0, "hash": sampleHash}}, {"export", map[string]any{"from_seq": 0, "limit": 10}}},
		"model_choice":  {{"resolve", map[string]any{"role": "writer", "job": "KIT-1"}}, {"price", map[string]any{"model": "kit/writer", "input_tokens": 1000, "output_tokens": 10}}},
	}
}

// Check runs every verb with a valid sample and tries what the router relies on. It proves that a
// program keeps the contract, not that its answers are right.
func Check(ctx context.Context, p *Program, port string, w io.Writer) error {
	tmp, remove, err := scratch.Dir("proofmill-kit-")
	if err != nil {
		return err
	}
	defer remove()
	src := filepath.Join(tmp, "src")
	os.Mkdir(src, 0o700)
	os.WriteFile(filepath.Join(src, "times.sh"), []byte("#!/bin/sh\necho $(($1 + $2))\n"), 0o700)
	os.WriteFile(filepath.Join(src, "test.sh"), []byte("#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ]\n"), 0o700)
	archive := filepath.Join(tmp, "source.tar")
	if err := pack(src, archive); err != nil {
		return err
	}
	all := samples(archive)
	if all[port] == nil {
		return fmt.Errorf("no port %q, there are: %s", port, strings.Join(slices.Sorted(maps.Keys(all)), ", "))
	}
	bad := 0
	report := func(name string, err error, note string) {
		if err != nil {
			bad++
			fmt.Fprintf(w, "FAIL  %s: %v\n", name, err)
			return
		}
		fmt.Fprintf(w, "ok    %s %s\n", name, note)
	}
	for _, s := range all[port] {
		if s.verb != "start" {
			var out json.RawMessage
			err := p.Call(ctx, port, s.verb, Key(port, s.verb), s.in, &out)
			report(s.verb, err, string(out))
			continue
		}
		var a, b struct {
			Handle string `json:"handle"`
		}
		key := Key(port, "start", time.Now().UnixNano())
		err := p.Call(ctx, port, "start", key, s.in, &a)
		report("start", err, a.Handle)
		if err != nil {
			continue
		}
		if err = p.Call(ctx, port, "start", key, s.in, &b); err == nil && a != b {
			err = fmt.Errorf("the same idempotency key started a second job: %q and %q", a.Handle, b.Handle)
		}
		report("start again with the same key", err, "")
		var out json.RawMessage
		state, err := p.Job(ctx, port, time.Minute, s.in, &out)
		report("start and status until the end", err, state+" "+string(out))
		err = p.Call(ctx, port, "cancel", key, a, &out)
		if err == nil && strings.Contains(string(out), `"running"`) {
			err = errors.New("after cancel the work must have ended")
		}
		report("cancel a job that may have ended", err, string(out))
		report("status of an unknown handle fails", refuses(p.Call(ctx, port, "status", key, map[string]string{"handle": "no-such-handle"}, &out)), "")
	}
	cmd := *p
	cmd.verb = "no-such-verb"
	var out json.RawMessage
	report("an unknown verb fails", refuses(cmd.once(ctx, port, all[port][0].verb, "k", all[port][0].in, &out)), "")
	if bad > 0 {
		return fmt.Errorf("%d checks failed", bad)
	}
	fmt.Fprintln(w, "the contract is kept; now test that it finds a planted defect")
	return nil
}

// refuses wants the exit code of a refusal. An answer that only breaks the contract is none.
func refuses(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil
	}
	if err == nil {
		return errors.New("it must end with an exit code that is neither 0 nor 10, but it answered: does the program read its input and the verb?")
	}
	return fmt.Errorf("it must end with an exit code that is neither 0 nor 10, got: %w", err)
}
