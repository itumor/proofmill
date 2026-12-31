package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// drafts plans one file after the other; the last one repeats.
type drafts struct {
	files, classes []string
	given          *contract.Plan
	asked          []string // why the earlier plans did not work
}

func pick(list []string, i int) string {
	if len(list) == 0 {
		return ""
	}
	return list[min(i, len(list)-1)]
}

func (d *drafts) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if in.Given != nil {
		return *in.Given, contract.Usage{Measured: true}, nil
	}
	d.asked = append(d.asked, in.Refused)
	n := len(d.asked) - 1
	class := pick(d.classes, n)
	if class == "" {
		class = "code"
	}
	return contract.Plan{Scope: "s", RiskClass: class, ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: []string{pick(d.files, n)}}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "true"}}}, contract.Usage{Measured: true}, nil
}

// rules allows plans of class code, as the real gates do, and asks a person about the others.
type rules struct {
	yes
	person bool // a person approved the plan
	auto   bool // the project works without a person
}

func (r rules) Approved(_ context.Context, _ contract.Ticket, p contract.Plan) (ports.Decision, error) {
	switch {
	case r.person:
		return ports.Decision{Allow: true, Reason: "approved by ann"}, nil
	case p.RiskClass != "code":
		return ports.Decision{Wait: true, Reason: "a person has to approve it"}, nil
	}
	if r.auto {
		return ports.Decision{Allow: true, Reason: ports.ByItself + "this project works without a person"}, nil
	}
	return ports.Decision{Allow: true, Reason: ports.ByRule + "plans of class code need no person"}, nil
}

type written struct {
	ports.Intake
	plan contract.Plan
}

func (g written) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, _, err := g.Intake.Ticket(ctx, i)
	return t, &g.plan, err
}

func (p *plant) count(t *testing.T, action string) (n int) {
	t.Helper()
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

// The writer changes x, and only a plan that names x lets that through.
func TestAPlanThatDoesNotWorkIsReplaced(t *testing.T) {
	tries := func(n float64) *config.Config { return &config.Config{Limits: map[string]float64{"repair_rounds": n}} }
	person := contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: []string{"y"}}}, AcceptanceChecks: []contract.Check{{Name: "1", Command: "true"}}}
	for name, c := range map[string]struct {
		drafts drafts
		gates  ports.Gates
		cfg    *config.Config
		given  *contract.Plan
		state  string
		plans  int // that the planner made
		thrown int
		says   string
	}{
		"the second plan is right":   {drafts{files: []string{"y", "x"}}, rules{}, nil, nil, "opened", 2, 1, ""},
		"nobody is asked":            {drafts{files: []string{"y", "x"}}, rules{auto: true}, nil, nil, "opened", 2, 1, ""},
		"the third plan is right":    {drafts{files: []string{"y", "z", "x"}}, rules{}, tries(5), nil, "opened", 3, 2, ""},
		"no plan is right":           {drafts{files: []string{"y"}}, rules{}, tries(9), nil, "refused", 3, 2, "outside the plan"},
		"no try is left":             {drafts{files: []string{"y"}}, rules{}, tries(1), nil, "refused", 1, 0, "no try is left"},
		"a person approved it":       {drafts{files: []string{"y", "x"}}, rules{person: true}, nil, nil, "refused", 1, 0, "outside the plan"},
		"a person wrote it":          {drafts{files: []string{"x"}}, rules{}, nil, &person, "refused", 0, 0, "outside the plan"},
		"the new one needs a person": {drafts{files: []string{"y", "x"}, classes: []string{"code", "secrets"}}, rules{}, nil, nil, "waiting", 2, 1, "a person has to approve it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &plant{gates: c.gates, cfg: c.cfg}
			p.start(t)
			r := p.router(t)
			r.planner = &c.drafts
			if c.given != nil {
				r.Intake = written{p, *c.given}
			}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			got := r.Results()[0]
			if got.State != c.state || !strings.Contains(got.Reason, c.says) || len(c.drafts.asked) != c.plans || p.count(t, "replan") != c.thrown {
				t.Fatalf("%s: %s, %d plans, %d thrown away", got.State, got.Reason, len(c.drafts.asked), p.count(t, "replan"))
			}
			for i, why := range c.drafts.asked {
				if strings.Count(why, "# Plan ") != i || i > 0 && (!strings.Contains(why, `"y"`) || !strings.Contains(why, `"x" is outside the plan`)) {
					t.Errorf("plan %d was made with %q", i+1, why)
				}
			}
			if c.thrown > 0 && len(p.fed) > 2 && p.fed[2] != "" {
				t.Errorf("the writer of the second plan starts with %q", p.fed[2])
			}
		})
	}
}

func TestBlocker(t *testing.T) {
	for _, same := range [][2]string{
		{"refused: a.go is outside the plan", "refused: b.go is outside the plan"},
		{"check 1 failed with exit code 1", "check 1 failed with exit code 2"},
	} {
		if blocker(same[0]) != blocker(same[1]) {
			t.Errorf("%q and %q count as two", same[0], same[1])
		}
	}
	if blocker("check 1 failed with exit code 1") == blocker("check 2 failed with exit code 1") {
		t.Error("two checks count as one")
	}
}

// A secret that the writer made up goes back to it, without the value. TestWhatIsNeverTriedAgain has the
// credential of the factory itself, which ends the job at once.
func TestASecretInTheChangeIsTakenOut(t *testing.T) {
	fake := "AKIA" + strings.Repeat("Q7", 8)
	p := &plant{writes: []string{"one\ntwo " + fake + "\n", "one\ntwo fake\n"}, gates: rules{}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" || len(p.fed) != 2 {
		t.Fatalf("%s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
	if !strings.HasPrefix(p.fed[1], "refused: the patch adds a AWS key (x, line 2)") || !strings.Contains(p.fed[1], "Take the secret out") {
		t.Errorf("the writer read %q", p.fed[1])
	}
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	all, _ := json.Marshal(recs)
	if strings.Contains(string(all)+strings.Join(p.fed, ""), fake) {
		t.Error("the value is in the log or in what the writer read")
	}

	p = &plant{writes: []string{fake + "\n"}, gates: rules{}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "refused" || !strings.Contains(r.Reason, "no try is left") || p.count(t, "replan") != 0 || len(p.fed) != 4 {
		t.Errorf("a writer that keeps it: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
}
