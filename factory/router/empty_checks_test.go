package router

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

const (
	readsNothing = "grep -o nothing missing 2>/dev/null | while read -r f; do exit 1; done"
	readsNone    = "cat missing 2>/dev/null | while read -r f; do exit 1; done"
)

// swapping is a plant whose checks are the built-in ones, and whose planner can be asked a second time.
type swapping struct {
	*plant
	off    bool // the setting
	first  contract.Plan
	answer func(*contract.Plan) // what the second answer changes in the first plan
	broken error                // of the second question
	price  contract.Usage       // of each question
	waits  bool                 // a person has to look at the plan
	given  *contract.Plan

	planned int
	asked   [][]ports.EmptyCheck
	shown   []contract.Plan // to the gate
	written []contract.Plan // what the writer got
	mu      sync.Mutex      // two checks can run at the same time
	ran     []string        // the commands of the checks
	early   int             // how many of them ran before the writer
	request ports.OpenIn
}

func (s *swapping) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, _, err := s.plant.Ticket(ctx, i)
	return t, s.given, err
}

func (s *swapping) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if in.Given != nil {
		return *in.Given, contract.Usage{Measured: true}, nil
	}
	s.planned++
	return s.first, s.price, nil
}

func (s *swapping) Replace(_ context.Context, _ ports.PlanIn, first contract.Plan, empty []ports.EmptyCheck) (contract.Plan, contract.Usage, error) {
	s.asked = append(s.asked, empty)
	first.Changes, first.AcceptanceChecks = slices.Clone(first.Changes), slices.Clone(first.AcceptanceChecks)
	if s.answer != nil {
		s.answer(&first)
	}
	return first, s.price, s.broken
}

func (s *swapping) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	s.request = in
	return s.plant.Open(ctx, in)
}

// noting is the writer, and remembers the plan that it got.
type noting struct {
	builder
	s *swapping
}

func (w noting) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	w.s.written, w.s.early = append(w.s.written, r.Plan), len(w.s.ran)
	return w.builder.Run(ctx, r)
}

// benchOf runs the command of a check in its tree.
type benchOf struct {
	ports.Sandbox
	s *swapping
}

func (benchOf) Ready(context.Context, string) error { return nil }
func (b benchOf) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	b.s.mu.Lock()
	b.s.ran = append(b.s.ran, r.Command[4]) // behind sh, -c, the wrapper and its name
	b.s.mu.Unlock()
	c := exec.CommandContext(ctx, "sh", "-c", r.Command[4])
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return ports.Outcome{ExitCode: exit.ExitCode(), Log: string(out) + "\n" + r.Command[6] + " 0\n"}, nil
	}
	return ports.Outcome{Log: string(out)}, err
}

// viewer is a gate that remembers the plans that it was asked about.
type viewer struct {
	yes
	s *swapping
}

func (v viewer) Approved(_ context.Context, _ contract.Ticket, p contract.Plan) (ports.Decision, error) {
	v.s.shown = append(v.s.shown, p)
	if v.s.waits {
		return ports.Decision{Wait: true, Reason: "a person has to approve it"}, nil
	}
	return ports.Decision{Allow: true, Reason: "approved by ann"}, nil
}

// weak is a plan whose second check proves nothing.
func weak(change func(*contract.Plan)) contract.Plan {
	p := planned(nil)
	p.AcceptanceChecks = []contract.Check{{Name: "says ours", Command: "grep ours x"}, {Name: "links exist", Command: readsNothing}}
	if change != nil {
		change(&p)
	}
	return p
}

func commandOf(i int, to string) func(*contract.Plan) {
	return func(p *contract.Plan) { p.AcceptanceChecks[i].Command = to }
}

func without(i int) func(*contract.Plan) {
	return func(p *contract.Plan) { p.AcceptanceChecks = slices.Delete(p.AcceptanceChecks, i, i+1) }
}

func (s *swapping) do(t *testing.T) Result {
	t.Helper()
	if s.plant == nil {
		s.plant = &plant{writes: []string{"ours\n"}}
	}
	if s.log == nil {
		s.start(t)
	}
	r := s.router(t)
	r.route.ReplaceEmptyChecks = !s.off
	r.Intake, r.planner, r.forge, r.gates = s, s, s, viewer{s: s}
	r.sandbox, r.writer = benchOf{s: s}, noting{builder{plant: s.plant}, s}
	all, err := ports.Get[ports.Check](ports.Env{Config: r.cfg, Route: r.route}, "tests")
	if err != nil {
		t.Fatal(err)
	}
	r.tests, r.checks = all, all
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

// swaps returns the records about replaced checks.
func (s *swapping) swaps(t *testing.T) (out []swap) {
	t.Helper()
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == swapAction {
			var one swap
			if err := json.Unmarshal(r.Detail, &one); err != nil {
				t.Fatal(err)
			}
			out = append(out, one)
		}
	}
	return out
}

// keeps checks that the planner was asked once and the writer got the first plan.
func (s *swapping) keeps(t *testing.T, why string) {
	t.Helper()
	s.do(t)
	if len(s.asked) != 1 || len(s.written) == 0 || !reflect.DeepEqual(s.written[0], s.first) {
		t.Errorf("asked %d times, the writer got %+v", len(s.asked), s.written)
	}
	if got := s.swaps(t); len(got) != 1 || got[0].Plan != "" || len(got[0].Replaced)+len(got[0].LeftOut) != 0 || !strings.Contains(got[0].Kept, why) {
		t.Errorf("the log says %+v, want %q", got, why)
	}
	if strings.Contains(s.request.Body, "Replaced:") || strings.Contains(s.request.Body, "Left out:") {
		t.Errorf("the request says\n%s", s.request.Body)
	}
}

func TestEmptyCheckIsReplacedBeforeTheWriter(t *testing.T) {
	s := &swapping{first: weak(nil), answer: commandOf(1, "test -s x")}
	if r := s.do(t); r.State != "opened" {
		t.Fatalf("%+v", r)
	}
	if len(s.asked) != 1 || len(s.asked[0]) != 1 || s.planned != 1 {
		t.Fatalf("the planner was asked %+v after %d plans", s.asked, s.planned)
	}
	if e := s.asked[0][0]; e.Name != "links exist" || e.Command != readsNothing || !strings.HasPrefix(e.Reason, "proves nothing: ") {
		t.Errorf("the planner was told %+v", e)
	}
	want := weak(commandOf(1, "test -s x"))
	if len(s.written) != 1 || !reflect.DeepEqual(s.written[0], want) || !reflect.DeepEqual(s.shown, []contract.Plan{want}) {
		t.Errorf("the writer got %+v, the gate %+v", s.written, s.shown)
	}
	for _, e := range s.request.Evidence {
		if e.Result != "passed" {
			t.Errorf("%+v", e)
		}
	}
	// What ran before the writer does not run again: the judge runs each check once, with the change.
	if late := s.ran[s.early:]; !slices.Equal(late, []string{"grep ours x", "test -s x"}) {
		t.Errorf("the judge ran %q", late)
	}

	// A plan without such a check makes no question and no record.
	s = &swapping{first: weak(without(1))}
	if r := s.do(t); r.State != "opened" || len(s.asked) != 0 || len(s.swaps(t)) != 0 {
		t.Errorf("%+v, asked %d times, %+v", r, len(s.asked), s.swaps(t))
	}
}

func TestEmptyCheckStaysWithoutTheSetting(t *testing.T) {
	s := &swapping{off: true, first: weak(nil), answer: commandOf(1, "test -s x")}
	if r := s.do(t); r.State != "opened" {
		t.Fatalf("%+v", r)
	}
	if len(s.asked) != 0 || s.early != 0 || len(s.swaps(t)) != 0 || !reflect.DeepEqual(s.written, []contract.Plan{s.first}) {
		t.Errorf("asked %d times, %d checks before the writer, which got %+v", len(s.asked), s.early, s.written)
	}
	i := slices.IndexFunc(s.request.Evidence, func(e contract.Evidence) bool { return e.Name == "plan: links exist" })
	if i < 0 || s.request.Evidence[i].Result != "skipped" || !strings.HasPrefix(s.request.Evidence[i].Summary, "proves nothing: ") {
		t.Errorf("%+v", s.request.Evidence)
	}
}

func TestSecondEmptyCheckKeepsTheFirstPlan(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(*contract.Plan)
		broken error
		why    string
	}{
		"another one that proves nothing": {answer: commandOf(1, readsNone), why: `"links exist" of the second answer proves nothing either`},
		"the same one":                    {why: "proves nothing either"},
		"no usable answer":                {broken: errors.New("the planner gave no usable answer"), why: "no usable answer"},
		"a secret":                        {answer: inCommand, why: "password or token"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &swapping{first: weak(nil), answer: c.answer, broken: c.broken}
			s.keeps(t, c.why)
			// The verdict of the judge is the one of today.
			if !slices.ContainsFunc(s.request.Evidence, func(e contract.Evidence) bool { return e.Name == "plan: links exist" && e.Result == "skipped" }) {
				t.Errorf("%+v", s.request.Evidence)
			}
			if strings.Contains(s.everything(t), fakeValue) {
				t.Error("the value is on disk")
			}
		})
	}
}

func TestReplacedCheckChangesNothingElse(t *testing.T) {
	for name, more := range map[string]func(*contract.Plan){
		"scope":           func(p *contract.Plan) { p.Scope = "another" },
		"files":           func(p *contract.Plan) { p.Changes[0].Files = []string{"x", "y"} },
		"class":           func(p *contract.Plan) { p.RiskClass = "docs" },
		"expected result": func(p *contract.Plan) { p.ExpectedResult = "less" },
		"remaining":       func(p *contract.Plan) { p.Remaining = "a part" },
		"another check":   commandOf(0, "test -s x"),
		"one check more": func(p *contract.Plan) {
			p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: "more", Command: "test -s x"})
		},
		"the good check is gone": without(0),
		"the name":               func(p *contract.Plan) { p.AcceptanceChecks[1].Name = "other" },
		"the repo":               func(p *contract.Plan) { p.AcceptanceChecks[1].Repo = "a/app" },
		"the order":              func(p *contract.Plan) { slices.Reverse(p.AcceptanceChecks) },
	} {
		t.Run(name, func(t *testing.T) {
			s := &swapping{first: weak(nil), answer: func(p *contract.Plan) { commandOf(1, "test -s x")(p); more(p) }}
			s.keeps(t, "the second answer ")
		})
	}
}

func TestRegressionAndLastRealCheckStay(t *testing.T) {
	guarded := func(p *contract.Plan) { // a regression check that proves nothing beside the other one
		p.Behaviour = "unchanged"
		p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: "as before", Command: readsNone, Regression: true})
	}
	for name, c := range map[string]struct {
		first  contract.Plan
		answer func(*contract.Plan)
		why    string
	}{
		"a regression check is left out":                   {weak(guarded), func(p *contract.Plan) { commandOf(1, "test -s x")(p); without(2)(p) }, `changes the check "as before"`},
		"a regression check is replaced":                   {weak(guarded), func(p *contract.Plan) { commandOf(1, "test -s x")(p); commandOf(2, "test -d .gitea")(p) }, `changes the check "as before"`},
		"only a regression check that cannot fail is left": {weak(func(p *contract.Plan) { guarded(p); without(0)(p) }), without(0), "leaves no check for a/app that can fail"},
		"no check is left":                                 {weak(without(0)), without(0), "acceptance_checks"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &swapping{first: c.first, answer: c.answer}
			s.keeps(t, c.why)
			for _, e := range s.asked[0] {
				if e.Name != "links exist" {
					t.Errorf("the planner was asked about %+v", e)
				}
			}
		})
	}
	// The last check may be replaced, and an empty one may go when another one can fail.
	for _, s := range []*swapping{{first: weak(without(0)), answer: commandOf(0, "grep ours x")}, {first: weak(nil), answer: without(1)}} {
		if r := s.do(t); r.State != "opened" || reflect.DeepEqual(s.written[0], s.first) {
			t.Errorf("%+v, the writer got %+v", r, s.written)
		}
	}
	// A regression check alone makes no question.
	s := &swapping{first: weak(func(p *contract.Plan) { guarded(p); without(1)(p) })}
	if s.do(t); len(s.asked) != 0 || !reflect.DeepEqual(s.written[0], s.first) {
		t.Errorf("asked %d times, the writer got %+v", len(s.asked), s.written)
	}
}

func TestApprovedPlanKeepsItsChecks(t *testing.T) {
	// The question comes before the person, and after the approval nothing is tried or asked again.
	s := &swapping{first: weak(nil), answer: commandOf(1, "test -s x"), waits: true}
	want := weak(commandOf(1, "test -s x"))
	if r := s.do(t); r.State != "waiting" || len(s.asked) != 1 || !reflect.DeepEqual(s.shown, []contract.Plan{want}) {
		t.Fatalf("%+v, asked %d times, a person saw %+v", r, len(s.asked), s.shown)
	}
	s.waits, s.ran = false, nil
	if r := s.do(t); r.State != "opened" || len(s.asked) != 1 || s.early != 0 || !reflect.DeepEqual(s.written, []contract.Plan{want}) {
		t.Errorf("%+v, asked %d times, %d checks before the writer, which got %+v", r, len(s.asked), s.early, s.written)
	}

	// A person approved the plan before the setting was there.
	s = &swapping{first: weak(nil), answer: commandOf(1, "test -s x"), waits: true, off: true}
	s.do(t)
	s.waits, s.off, s.ran = false, false, nil
	if r := s.do(t); r.State != "opened" || len(s.asked) != 0 || s.early != 0 || !reflect.DeepEqual(s.written, []contract.Plan{s.first}) {
		t.Errorf("%+v, asked %d times, the writer got %+v", r, len(s.asked), s.written)
	}

	// A person wrote the plan.
	mine := weak(nil)
	s = &swapping{given: &mine, answer: commandOf(1, "test -s x")}
	if r := s.do(t); r.State != "opened" || len(s.asked) != 0 || s.early != 0 || !reflect.DeepEqual(s.written, []contract.Plan{mine}) {
		t.Errorf("%+v, asked %d times, the writer got %+v", r, len(s.asked), s.written)
	}
}

func TestReplacedChecksAreNamed(t *testing.T) {
	for name, restart := range map[string]bool{"in one run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			s := &swapping{waits: restart, answer: func(p *contract.Plan) { commandOf(1, "test -s x")(p); without(2)(p) }, first: weak(func(p *contract.Plan) {
				p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: "format", Command: readsNone})
			})}
			r := s.do(t)
			if restart {
				s.waits = false
				r = s.do(t)
			}
			if r.State != "opened" {
				t.Fatalf("%+v", r)
			}
			got := s.swaps(t)
			if len(got) != 1 || !slices.Equal(got[0].Empty, []string{"links exist", "format"}) || !slices.Equal(got[0].Replaced, []string{"links exist"}) || !slices.Equal(got[0].LeftOut, []string{"format"}) || got[0].Kept != "" {
				t.Errorf("the log says %+v", got)
			}
			plan, rest, _ := strings.Cut(s.request.Body, "\nThese checks of the first plan could not fail")
			if note, _, ok := strings.Cut(rest, "**Evidence**"); !ok || !strings.Contains(plan, "**Ticket and plan**") || !strings.Contains(note, "\nReplaced: links exist\nLeft out: format\n") {
				t.Errorf("the request says\n%s", s.request.Body)
			}
		})
	}
}

func TestSecondQuestionCountsForTheJob(t *testing.T) {
	price := contract.Usage{InputTokens: 10, OutputTokens: 3, USD: 1, Measured: true}
	s := &swapping{first: weak(nil), answer: commandOf(1, "test -s x"), price: price}
	if r := s.do(t); r.State != "opened" {
		t.Fatalf("%+v", r)
	}
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	var end struct{ Usage contract.Usage }
	for _, r := range recs {
		if r.Action == "job.opened" {
			if err := json.Unmarshal(r.Detail, &end); err != nil {
				t.Fatal(err)
			}
		}
	}
	if end.Usage.InputTokens != 20 || end.Usage.OutputTokens != 6 || end.Usage.USD != 2 {
		t.Errorf("the job used %+v", end.Usage)
	}

	// It can reach the limit of the job, also with an answer that is thrown away. Then no writer starts.
	for _, broken := range []error{nil, errors.New("no usable answer")} {
		s = &swapping{plant: &plant{writes: []string{"ours\n"}, cfg: &config.Config{Limits: config.Limits{"usd_per_run": 1.5}}},
			first: weak(nil), answer: commandOf(1, "test -s x"), price: price, broken: broken}
		if r := s.do(t); r.State != "failed" || len(s.asked) != 1 || len(s.written) != 0 {
			t.Errorf("%+v, asked %d times, %d runs of the writer", r, len(s.asked), len(s.written))
		}
	}
}

// hollow is a provider of tests that says which checks of each repo prove nothing.
type hollow map[string][]string

func (f hollow) Probe(_ context.Context, in []ports.CheckIn, _ bool) (out [][]ports.Probed, _ error) {
	for _, one := range in {
		var list []ports.Probed
		for _, k := range one.Plan.AcceptanceChecks {
			p := ports.Probed{Check: k.Name}
			if slices.Contains(f[one.Repo], k.Name) {
				p.Empty = "proves nothing"
			}
			list = append(list, p)
		}
		out = append(out, list)
	}
	return out, nil
}

// The judge runs a check for every repo in each of them, so it has to be able to fail in each. Where it can fail in one
// it may be replaced, but not left out, and each repo needs a check that can fail.
func TestEmptyCheckInSeveralRepos(t *testing.T) {
	p := contract.Plan{AcceptanceChecks: []contract.Check{{Name: "app", Command: "a", Repo: "t/app"}, {Name: "all", Command: "b"}, {Name: "none", Command: "c"}, {Name: "web", Command: "d", Repo: "t/web"}}}
	j := &job{Router: &Router{cfg: &config.Config{}, models: &plant{}}}
	units := []*unit{{repo: "t/app"}, {repo: "t/web"}}
	try := func(f hollow) trial {
		t.Helper()
		got, err := j.trial(t.Context(), f, units, p, false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, where := range []string{"t/app", "t/web"} {
		f := hollow{"t/app": {"none"}, "t/web": {"none"}}
		f[where] = append(f[where], "all")
		got := try(f)
		if got.bare != "" || got.empty[0] != "" || got.empty[3] != "" || got.empty[2] != "proves nothing (in t/app)" || got.some[2] {
			t.Errorf("%+v", got)
		}
		if !got.some[1] || !got.replaceable(p, 1) || !strings.Contains(got.empty[1], "(in "+where+"); it can fail in another repo") {
			t.Errorf("%+v", got)
		}
		if err := got.holds(p); err == nil || !strings.Contains(err.Error(), `"all"`) {
			t.Errorf("an answer with such a check: %v", err)
		}
		change := func(f func(*contract.Plan)) contract.Plan {
			now := p
			now.AcceptanceChecks = slices.Clone(p.AcceptanceChecks)
			f(&now)
			return now
		}
		if replaced, left, err := exchanged(p, change(func(p *contract.Plan) { commandOf(1, "e")(p); without(2)(p) }), got); err != nil || !slices.Equal(replaced, []string{"all"}) || !slices.Equal(left, []string{"none"}) {
			t.Errorf("%q %q %v", replaced, left, err)
		}
		if _, _, err := exchanged(p, change(without(1)), got); err == nil || !strings.Contains(err.Error(), `leaves out the check "all"`) {
			t.Errorf("without it: %v", err)
		}
	}
	if got := try(hollow{"t/web": {"none", "all", "web"}}); got.bare != "t/web" || got.empty[3] == "" {
		t.Errorf("%+v", got)
	}
}

// Only gitleaks knows the form of this secret. It looks at the second answer as at the first plan, and what it finds
// makes no further question.
func TestSecondAnswerIsScanned(t *testing.T) {
	box := scanner(t, &stand{})
	s := &swapping{first: weak(nil), answer: commandOf(1, "grep "+planted+" x")}
	s.keeps(t, "a secret that gitleaks finds")
	if s.planned != 1 || len(box.runs) == 0 {
		t.Errorf("%d plans, %d scans", s.planned, len(box.runs))
	}
	if slices.ContainsFunc(s.ran, func(c string) bool { return strings.Contains(c, planted) }) || strings.Contains(s.everything(t), planted) {
		t.Error("the command ran, or the value is on disk")
	}
}
