package plan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func billing() ports.PlanIn {
	return ports.PlanIn{Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "Bill in `main`", Body: "Move `billing_v2` to `other_term`.", Author: "x", URL: "u"}}
}

// clarifying is a planner with the setting on, whose repo also holds files, by name.
func clarifying(t *testing.T, f *fake, files map[string]string) planner {
	t.Helper()
	p := fromModel(t, f)
	p.env.Config.Features["clarify"] = config.Feature{On: true}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(remote, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit(t)
	return p
}

func commit(t *testing.T) {
	t.Helper()
	for _, a := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "--allow-empty", "-qm", "about billing_v2"}} {
		c := exec.Command("git", a...)
		c.Dir = remote
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
}

func refusedFor(t *testing.T, p planner, f *fake, in ports.PlanIn, want string) {
	t.Helper()
	_, used, err := p.Plan(context.Background(), in)
	if err == nil || err.Error() != want || !ports.IsFinal(err) {
		t.Errorf("want the final reason %q, got %v", want, err)
	}
	if len(f.runs) != 0 || used != (contract.Usage{}) {
		t.Errorf("a model ran: %+v %+v", f.runs, used)
	}
}

func TestOpenTermRefused(t *testing.T) {
	// The message of the commit holds the term, and .git is no file of the repo.
	f := &fake{}
	refusedFor(t, clarifying(t, f, nil), f, billing(), "open term: billing_v2")

	f = &fake{}
	refusedFor(t, clarifying(t, f, map[string]string{"a.md": "billing_v2"}), f, billing(), "open term: other_term")

	in := billing()
	in.Ticket.Title = "Remove `old_title`"
	f = &fake{}
	refusedFor(t, clarifying(t, f, nil), f, in, "open term: old_title")

	// A link to a file of the host defines nothing.
	host := filepath.Join(t.TempDir(), "host")
	if err := os.WriteFile(host, []byte("billing_v2 other_term"), 0o600); err != nil {
		t.Fatal(err)
	}
	f = &fake{}
	p := clarifying(t, f, nil)
	if err := os.Symlink(host, filepath.Join(remote, "link")); err != nil {
		t.Fatal(err)
	}
	commit(t)
	refusedFor(t, p, f, billing(), "open term: billing_v2")
}

func TestKnownTermPlanned(t *testing.T) {
	f := &fake{answers: []string{text("main.go", "go test ./...")}}
	p := clarifying(t, f, map[string]string{"a.md": "The billing_v2 service.\n", "b.go": "var other_term = 1\n"})
	if _, _, err := p.Plan(context.Background(), billing()); err != nil || len(f.runs) != 1 {
		t.Errorf("%v, %d runs", err, len(f.runs))
	}

	// One repo of the route is enough.
	dir := t.TempDir()
	for name, text := range map[string]string{"a/b": "x", "c/d": "billing_v2"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "f"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if term, err := openTerm(context.Background(), dir, []string{"billing_v2"}); term != "" || err != nil {
		t.Error(term, err)
	}

	got := terms("`a` and ``no ` term`` and ` b c `, `` ` ``\n```go\n`no`\n```\n~~~\n`no`\n~~~\nan open ` mark\n```no``` `d`\r\n")
	if want := []string{"a", "b c", "d"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestClarifyOffPlansAsBefore(t *testing.T) {
	for name, set := range map[string]func(map[string]config.Feature){
		"not named": func(map[string]config.Feature) {},
		"off":       func(m map[string]config.Feature) { m["clarify"] = config.Feature{} },
	} {
		f := &fake{answers: []string{text("main.go", "go test ./...")}}
		p := fromModel(t, f)
		set(p.env.Config.Features)
		if _, _, err := p.Plan(context.Background(), billing()); err != nil || len(f.runs) != 1 {
			t.Errorf("%s: %v, %d runs", name, err, len(f.runs))
		}
	}

	// A plan in the ticket is taken as it is, also with the setting on.
	f := &fake{}
	p := clarifying(t, f, nil)
	in, given := billing(), good()
	in.Given = &given
	if _, _, err := p.Plan(context.Background(), in); err != nil || len(f.runs) != 0 {
		t.Errorf("given plan: %v, %d runs", err, len(f.runs))
	}
}

func TestClarifySettingLoads(t *testing.T) {
	load := func(features string) (*config.Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := `version: 1
connections:
  in: { type: file, path: tickets }
  gh: { type: github, token: "env:T" }
routes:
  - from: { connection: in }
    to: { connection: gh, repos: [a/b] }
` + features
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.Load(file)
	}
	for features, on := range map[string]bool{
		"":                                       false,
		"features: { clarify: {} }\n":            false,
		"features: { clarify: { on: false } }\n": false,
		"features: { clarify: { on: true } }\n":  true,
	} {
		if c, err := load(features); err != nil || c.Feature("clarify").On != on {
			t.Errorf("%q: %v", features, err)
		}
	}
	if _, err := load("features: { clarify: { on: true, terms: [x] } }\n"); err == nil {
		t.Error("a setting that does not exist was accepted")
	}
}
