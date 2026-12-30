package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const checklist = "Intro\r\n\r\n- [ ] The list is SORTED by name\r\n  - [ ] an empty list prints nothing\r\n- [x] done before\r\n- [ ] \r\n* no box\r\n"

// withCoverage makes the planner from its settings, as the factory does.
func withCoverage(t *testing.T, e ports.Env, coverage any) planner {
	t.Helper()
	if e.Config == nil {
		e.Config = &config.Config{}
	}
	e.Settings = map[string]any{"on": true}
	if coverage != nil {
		e.Settings["coverage"] = coverage
	}
	p, err := newPlanner(e)
	if err != nil {
		t.Fatal(err)
	}
	return p.(planner)
}

func named(names ...string) contract.Plan {
	p := good()
	p.AcceptanceChecks = nil
	for _, n := range names {
		p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: n, Command: "go test ./..."})
	}
	return p
}

func given(p contract.Plan, body string) ports.PlanIn {
	return ports.PlanIn{Given: &p, Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Body: body}}
}

var on = map[string]any{"on": true}

func TestCoverageAccepts(t *testing.T) {
	pl := withCoverage(t, ports.Env{}, on)
	for name, in := range map[string]ports.PlanIn{
		"a check for each line": given(named("the list is sorted by name", " An empty list "), checklist),
		"one check for both":    given(named("list"), checklist),
		"no checklist":          given(named("unit"), "Text only, and a - [ ] in the middle"),
	} {
		if _, _, err := pl.Plan(t.Context(), in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCoverageRefuses(t *testing.T) {
	pl := withCoverage(t, ports.Env{}, on)
	for name, c := range map[string]struct {
		plan contract.Plan
		want string
	}{
		"second line": {named("sorted by name"), "refused: not covered: an empty list prints nothing"},
		"first line":  {named("empty list"), "refused: not covered: The list is SORTED by name"},
		"blank name":  {named("sorted by name", "  "), "refused: not covered: an empty list prints nothing"},
	} {
		_, _, err := pl.Plan(t.Context(), given(c.plan, checklist))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// The model reads the reason and tries once more.
	answerFor := func(name string) string { return strings.Replace(text("main.go", "go test ./..."), "unit", name, 1) }
	in := given(good(), "- [ ] the list is sorted")
	in.Given = nil
	f := &fake{answers: []string{answerFor("unit"), answerFor("the list is sorted")}}
	if _, _, err := withCoverage(t, fromModel(t, f).env, on).Plan(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if len(f.runs) != 2 || !strings.Contains(f.runs[1].Feedback, "not covered: the list is sorted") {
		t.Errorf("want one retry with the reason: %+v", f.runs)
	}
	f = &fake{answers: []string{answerFor("unit"), answerFor("unit")}}
	if _, _, err := withCoverage(t, fromModel(t, f).env, on).Plan(t.Context(), in); err == nil || !strings.Contains(err.Error(), "not covered: the list is sorted") {
		t.Error("the model left the line open twice:", err)
	}
}

func TestCoverageOff(t *testing.T) {
	for name, coverage := range map[string]any{"absent": nil, "empty": map[string]any{}, "off": map[string]any{"on": false}} {
		if _, _, err := withCoverage(t, ports.Env{}, coverage).Plan(t.Context(), given(named("sorted by name"), checklist)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCoverageSetting(t *testing.T) {
	load := func(coverage string) (*config.Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: http://127.0.0.1:1, token: env:PROOFMILL_TEST }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/b] }
features:
  plan: { on: true, coverage: ` + coverage + ` }
`
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.Load(file)
	}
	c, err := load("{ on: true }")
	if err != nil {
		t.Fatal(err)
	}
	p, err := newPlanner(ports.Env{Config: c, Settings: c.Feature("plan").Settings})
	if err != nil || !p.(planner).covered {
		t.Errorf("the setting does not reach the planner: %+v %v", p, err)
	}
	for _, bad := range []string{"{ onn: true }", "{ on: maybe }", "true"} {
		if _, err := load(bad); err == nil {
			t.Errorf("coverage: %s was accepted", bad)
		}
	}
}
