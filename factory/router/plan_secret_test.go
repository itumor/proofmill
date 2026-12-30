package router

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// The values are put together here, so that this file holds none itself.
var (
	fakeValue = strings.Repeat("Q7", 8)
	fakeKey   = "AKIA" + fakeValue
	fakePair  = "pass" + "word: '" + fakeValue + "'"
)

// leaky answers with one plan after the other; the last one repeats.
type leaky struct {
	plant *plant
	plans []contract.Plan
	asked []string // what it read about the earlier plans
	wrote []int    // how often the writer had run by then
}

func (l *leaky) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if in.Given != nil {
		return *in.Given, contract.Usage{Measured: true}, nil
	}
	l.asked, l.wrote = append(l.asked, in.Refused), append(l.wrote, len(l.plant.fed))
	return l.plans[min(len(l.asked), len(l.plans))-1], contract.Usage{Measured: true}, nil
}

// planned is a plan that works, after change.
func planned(change func(*contract.Plan)) contract.Plan {
	p := contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: []string{"x"}}},
		AcceptanceChecks: []contract.Check{{Name: "first", Command: "true"}, {Name: "second", Command: "true"}}}
	if change != nil {
		change(&p)
	}
	return p
}

func inCommand(p *contract.Plan) { p.AcceptanceChecks[1].Command = "echo \"" + fakePair + "\"" }

// everything is all that the job left on disk: the audit log, the ledger and the transcripts.
func (p *plant) everything(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		all.Write(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

func (l *leaky) do(t *testing.T, given *contract.Plan) Result {
	t.Helper()
	l.plant.start(t)
	r := l.plant.router(t)
	r.planner = l
	if given != nil {
		r.Intake = written{l.plant, *given}
	}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func TestAPlanWithASecretIsReplacedBeforeTheWriter(t *testing.T) {
	l := &leaky{plant: &plant{gates: rules{}}, plans: []contract.Plan{planned(inCommand), planned(nil)}}
	if r := l.do(t, nil); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	p := l.plant
	if len(l.asked) != 2 || l.wrote[1] != 0 || len(p.fed) != 1 {
		t.Errorf("%d plans, the writer ran %v times before them and %d times in all", len(l.asked), l.wrote, len(p.fed))
	}
	if !strings.Contains(l.asked[1], "password or token in the command of acceptance check 2") {
		t.Errorf("the planner read %q", l.asked[1])
	}
	if got := p.tries(t); p.count(t, "replan") != 1 || p.count(t, "plan") != 1 || len(got) != 1 || got[0].Step != "plan" {
		t.Errorf("%d new plans, %d accepted plans, tries %+v", p.count(t, "replan"), p.count(t, "plan"), got)
	}

	// It counts for the same limit as a plan whose change was refused.
	outside := planned(func(p *contract.Plan) { p.Changes[0].Files = []string{"y"} })
	l = &leaky{plant: &plant{gates: rules{}, cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 9}}}, plans: []contract.Plan{planned(inCommand), outside}}
	if r := l.do(t, nil); r.State != "refused" || !strings.Contains(r.Reason, "outside the plan") || len(l.asked) != maxPlans+1 || l.plant.count(t, "replan") != maxPlans {
		t.Errorf("%s: %s, %d plans", r.State, r.Reason, len(l.asked))
	}
}

func TestASecondPlanWithASecretIsRefusedBeforeTheWriter(t *testing.T) {
	bad := planned(inCommand)
	for name, c := range map[string]struct {
		given *contract.Plan
		tries float64
		title string
		plans int
	}{
		"the second plan has one too": {nil, 9, "", 2},
		"a person wrote the plan":     {&bad, 9, "", 0},
		"no try is left":              {nil, 0, "", 1},
		"the ticket has one":          {nil, 9, fakeKey, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := &plant{gates: rules{}, cfg: &config.Config{Limits: map[string]float64{"repair_rounds": c.tries}}}
			l := &leaky{plant: p, plans: []contract.Plan{bad}}
			want := "refused: the ticket or plan contains a password or token"
			var r Result
			if c.title == "" {
				r = l.do(t, c.given)
			} else {
				l.plans, want = []contract.Plan{planned(nil)}, "refused: the ticket or plan contains a AWS key"
				p.start(t)
				router := p.router(t)
				router.planner, router.Intake = l, titled{p, c.title}
				router.Do(t.Context(), domain.Issue{Identifier: "1"})
				r = router.Results()[0]
			}
			if r.State != "refused" || r.Reason != want {
				t.Errorf("%s: %s", r.State, r.Reason)
			}
			if len(l.asked) != c.plans || len(p.fed) != 0 || p.count(t, "plan") != 0 || p.count(t, "replan") != max(c.plans-1, 0) {
				t.Errorf("%d plans, %d accepted, %d new ones, %d runs of the writer", len(l.asked), p.count(t, "plan"), p.count(t, "replan"), len(p.fed))
			}
			if strings.Contains(p.everything(t), fakeValue) {
				t.Error("the value is on disk")
			}
		})
	}

	t.Run("a person may have approved the stored plan", func(t *testing.T) {
		p := &plant{gates: rules{person: true}}
		p.start(t)
		l := &leaky{plant: p, plans: []contract.Plan{planned(nil)}}
		j := &job{Router: p.router(t), kept: &bad}
		j.planner = l
		if state, err := j.makePlan(t.Context(), nil); state != "refused" || err == nil || len(l.asked) != 0 {
			t.Errorf("%s: %v, %d plans", state, err, len(l.asked))
		}
	})
}

type titled struct {
	ports.Intake
	title string
}

func (i titled) Ticket(ctx context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, p, err := i.Intake.Ticket(ctx, issue)
	t.Title = i.title
	return t, p, err
}

func TestTheValueInAPlanIsNeverRepeated(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*contract.Plan)
		value  string
		place  string
	}{
		"scope":    {func(p *contract.Plan) { p.Scope = fakePair }, fakeValue, "password or token in the field scope"},
		"expected": {func(p *contract.Plan) { p.ExpectedResult = fakeKey }, fakeValue, "AWS key in the field expected_result"},
		"file":     {func(p *contract.Plan) { p.Changes[0].Files = []string{"x", fakeKey} }, fakeValue, "AWS key in the files of change 1"},
		"name":     {func(p *contract.Plan) { p.AcceptanceChecks[0].Name = fakeKey }, fakeValue, "AWS key in the name of acceptance check 1"},
		"command":  {inCommand, fakeValue, "password or token in the command of acceptance check 2"},
		"name and command": {func(p *contract.Plan) {
			p.AcceptanceChecks[0] = contract.Check{Name: "pass" + "word", Command: "'" + fakeValue + "'"}
		}, fakeValue, "acceptance check 1, its name and command together"},
		"own credential": {func(p *contract.Plan) { p.Scope = "use hush-hush" }, "hush-hush", "credential of the router in the field scope"},
		"unknown risk":   {func(p *contract.Plan) { p.RiskClass = fakeKey }, fakeValue, "AWS key in the field risk_class"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, second := range []contract.Plan{planned(nil), planned(c.change)} {
				l := &leaky{plant: &plant{gates: rules{}}, plans: []contract.Plan{planned(c.change), second}}
				r := l.do(t, nil)
				if len(l.asked) != 2 || !strings.Contains(l.asked[1], c.place) {
					t.Fatalf("%s: %s, the planner read %q", r.State, r.Reason, l.asked)
				}
				for where, text := range map[string]string{"the reason": r.Reason, "the text for the planner": strings.Join(l.asked, ""), "the log": l.plant.everything(t)} {
					if strings.Contains(text, c.value) {
						t.Errorf("%s: the value is in %s", r.State, where)
					}
				}
			}
		})
	}
	if got := leaks(planned(nil), "AWS key", nil); got != "AWS key in the plan as a whole" {
		t.Error(got)
	}
}
