package router

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

var errDrained = errors.New("somebody drains the run")

// kept is what the drained run before left on disk, or nil.
func (p *plant) kept(t *testing.T, r Result) *saved {
	t.Helper()
	if r.State != "waiting" || !strings.Contains(r.Reason, errDrained.Error()) {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	s, err := p.router(t).savedStep("T-1")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// relay is an exam in a repo with scenarios, whose writer keeps the files that it gets. It can be drained.
type relay struct {
	*exam
	c     *copier
	order error
	lag   int                                // how often somebody still asks for the order before it arrives
	steps []string                           // of a model
	on    func(step string)                  // runs in the middle of each of them, and of each command, whose name is ""
	says  func(review int) contract.Evidence // nil: the reviewer finds nothing
}

func newRelay(t *testing.T, p *plant) *relay {
	t.Helper()
	c := &copier{builder: builder{plant: p}}
	lists(t, true, c, nil)
	p.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"tester": true}}
	return &relay{exam: &exam{plant: p, body: "Please.\n\n- " + wish + "\n", answers: []string{tests(t, wish, "grep -q two x")}}, c: c}
}

type relayBox struct {
	ports.Sandbox
	*relay
}

func (r *relay) step(name string) {
	if name != "" {
		r.steps = append(r.steps, name)
	}
	if r.on != nil {
		r.on(name)
	}
}

func (b relayBox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	b.step(r.Role)
	if r.Role == "writer" {
		b.wrote, b.guides = append(b.wrote, all(r)), append(b.guides, r.Guide)
		return b.c.Run(ctx, r)
	}
	return examBox{exam: b.exam}.Run(ctx, r)
}

type relayPlanner struct {
	ports.Planner
	*relay
}

func (p relayPlanner) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p.step("planner")
	return p.plant.Plan(ctx, in)
}

type relayReviewer struct{ *relay }

func (r relayReviewer) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	r.step("reviewer")
	e := contract.Evidence{Name: "review", Result: "passed"}
	if r.says != nil {
		e = r.says(r.did("reviewer"))
	}
	return []contract.Evidence{e}, contract.Usage{}, nil
}

func (r *relay) did(step string) (n int) {
	for _, s := range r.steps {
		if s == step {
			n++
		}
	}
	return n
}

// once is one run, which begins without an order.
func (r *relay) once(ctx context.Context, t *testing.T) Result {
	t.Helper()
	r.order = nil
	f := r.router(t)
	f.Intake, f.models, f.forge, f.gates = examIntake{r.exam}, examModels{r.exam}, examForge{r.exam}, examGates{exam: r.exam}
	f.planner, f.sandbox, f.writer = relayPlanner{relay: r}, relayBox{relay: r}, relayBox{relay: r}
	f.checks, f.guide, f.Drain = []ports.Check{relayReviewer{r}}, "the packs", func() error {
		if r.order != nil && r.lag > 0 {
			r.lag--
			return nil
		}
		return r.order
	}
	f.Do(ctx, domain.Issue{Identifier: "1"})
	return f.Results()[0]
}

// The writer gets no scenario after a drain either, and the work that is kept does not delete one.
func TestADrainKeepsTheScenariosHidden(t *testing.T) {
	run := func(ctx context.Context, t *testing.T, c *copier, order *error) Result {
		t.Helper()
		r := c.router(t)
		r.writer, r.planner, r.checks, r.guide = c, c, []ports.Check{c}, "Look at "+loginFile+".\n"
		r.Drain = func() error { return *order }
		r.Do(ctx, domain.Issue{Identifier: "1"})
		return r.Results()[0]
	}
	sees := func(t *testing.T, c *copier) {
		t.Helper()
		for i, files := range c.seen {
			for _, f := range secretFiles {
				if _, there := files[f]; there {
					t.Errorf("run %d of the writer sees %s", i+1, f)
				}
			}
			if said := c.guides[i] + c.fed[i]; strings.Contains(said, "login.sh") || !strings.Contains(said, hiddenNote) {
				t.Errorf("run %d of the writer hears %q", i+1, said)
			}
		}
		if got := c.file(t, loginFile); got != "echo login" {
			t.Errorf("the scenario is %q in the request", got)
		}
	}

	// The files of the first writer are prepared for the second one when the time limit ends it.
	t.Run("a repair that is cut off", func(t *testing.T) {
		t.Parallel()
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n", "2\n", "3\n"}}},
			verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: loginFile + " says no"}}}
		lists(t, true, c, nil)
		var order error
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.change = func(run int, _ string) error {
			if run != 2 {
				return nil
			}
			order = errDrained
			cancel()
			return ctx.Err()
		}
		s := c.kept(t, run(ctx, t, c, &order))
		if len(s.Units) != 1 || !strings.Contains(string(s.Units[0].Patch), "+1") || strings.Contains(string(s.Units[0].Patch), ".sh") {
			t.Fatalf("kept: %+v", s.Units)
		}
		order = nil
		if r := run(t.Context(), t, c, &order); r.State != "opened" || len(c.seen) != 3 || c.seen[2]["x"] != "1\n" || c.seen[2]["e2e/help.txt"] != "help\n" {
			t.Fatalf("%s: %s, the writer began with %q", r.State, r.Reason, c.seen[len(c.seen)-1])
		}
		sees(t, c)
		if !strings.Contains(c.fed[2], "says no") || len(c.tries(t)) != 1 {
			t.Errorf("the writer heard %q, tries %+v", c.fed[2], c.tries(t))
		}
	})
	for name, list := range map[string]string{"a conflict": "", "a conflict in a new scenario": "scenarios: [" + loginFile + ", x]\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &copier{builder: builder{plant: &plant{writes: []string{"ours\n", mark + "ours\ntheirs\n", "both\n"}, solves: true}}}
			p := lists(t, true, c, nil)
			p.clash, p.then = p.merges, func() { p.push(t, "main", "x", "theirs\n") }
			var order error
			c.change = func(run int, _ string) error {
				if run == 2 {
					order = errDrained
				}
				return nil
			}
			if s := c.kept(t, run(t.Context(), t, c, &order)); len(s.Units) != 1 || !s.Units[0].Solve {
				t.Fatalf("kept: %+v", s.Units)
			}
			order = nil
			if list != "" {
				p.push(t, "main", listFile, list)
			}
			r := run(t.Context(), t, c, &order)
			if list != "" {
				if len(c.seen) != 2 || !strings.Contains(r.Reason, "x is a scenario, and only a person may change it") {
					t.Errorf("%s: %s, %d runs of the writer", r.State, r.Reason, len(c.seen))
				}
				return
			}
			if r.State != "opened" || r.Reason != "" || len(c.seen) != 3 || c.file(t, "x") != "both" || len(c.tries(t)) != 2 {
				t.Fatalf("%s: %s, %d runs of the writer, tries %+v", r.State, r.Reason, len(c.seen), c.tries(t))
			}
			if sees(t, c); !strings.Contains(c.fed[2], "left a conflict mark in x") {
				t.Errorf("the writer heard %q", c.fed[2])
			}
		})
	}
}

// The tests from the ticket are written once, and they judge the change also when a drain came between.
func TestADrainKeepsTheTestsOfTheTester(t *testing.T) {
	for name, c := range map[string]struct {
		at    string // the model step that is drained; empty: the tests from the ticket are cut off
		steps string // of the next run
		says  bool   // the reviewer refuses the first patch
		move  bool   // the base has news when the next run begins
	}{
		"before the tester":            {at: "planner", steps: "tester writer reviewer"},
		"after the tester":             {at: "tester", steps: "writer reviewer"},
		"after the writer":             {at: "writer", steps: "reviewer"},
		"before a repair":              {at: "reviewer", steps: "writer reviewer", says: true},
		"in its tests":                 {},
		"in its tests, and a new base": {steps: "reviewer", move: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRelay(t, &plant{writes: []string{"two\n"}})
			r.answers = []string{tests(t, wish, "grep -q two x", "The ticket does not say this.", "true")}
			if c.says {
				r.says = func(review int) contract.Evidence {
					return contract.Evidence{Name: "review", Result: map[bool]string{true: "failed", false: "passed"}[review == 1], Summary: "too slow"}
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.on = func(step string) {
				if step != c.at || step == "" && r.did("writer") == 0 {
					return
				}
				if r.order = errDrained; step == "" {
					cancel()
				}
			}
			if s := r.kept(t, r.once(ctx, t)); (s == nil) != (c.at == "planner") {
				t.Fatalf("kept: %+v", s)
			}
			if c.move {
				r.push(t, "main", "y", "more\n")
			}
			r.on = nil
			before, ran := len(r.steps), r.ran
			if got := r.once(t.Context(), t); got.State != "opened" {
				t.Fatalf("%s: %s", got.State, got.Reason)
			}
			if got := strings.Join(r.steps[before:], " "); got != c.steps {
				t.Errorf("the next run did %q, want %q", got, c.steps)
			}
			if r.ran-ran != 2 || len(r.seen) != 1 || !slices.Equal(said(r.seen[0]), []string{"ticket test 1 passed"}) {
				t.Errorf("%d commands, and the gate got %+v", r.ran-ran, r.seen)
			}
			if len(r.asked) != 1 {
				t.Errorf("%d runs of the tester", len(r.asked))
			}
			if n := r.count(t, "round"); c.at == "" && !c.move && n != 1 {
				t.Errorf("the log has the round that passed before the drain %d times", n)
			}
			recs, err := r.log.Records()
			if err != nil {
				t.Fatal(err)
			}
			for _, rec := range recs {
				if rec.Action == "tester" && !strings.Contains(string(rec.Detail), `"left_out":1`) {
					t.Errorf("the test that nobody can use is forgotten: %s", rec.Detail)
				}
			}
			for i, all := range r.wrote {
				if strings.Contains(all, probeMark) || strings.Contains(all, "grep -q two") || !strings.Contains(r.guides[i], testerGuide) {
					t.Errorf("run %d of the writer sees the test, or does not hear of it:\n%s", i+1, all)
				}
			}
			if _, log := r.actions(t); strings.Contains(log, probeMark) {
				t.Error("the log holds the test")
			}
		})
	}
}

// A drain ends the wait for a forge that is away. The next run waits again, and goes on with the kept work.
func TestADrainEndsTheWaitForTheForge(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{state: step{n: 1000, err: err503}, ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n", "c\n"}}
		p.start(t)
		var order func() error
		run := func(forge ports.Forge) Result {
			r := p.router(t)
			r.forge, r.Drain = forge, func() error { return order() }
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			return r.Results()[0]
		}
		ends := func(r Result, writers, tries int) {
			t.Helper()
			if r.State != "waiting" || !strings.Contains(r.Reason, errDrained.Error()) || len(p.fed) != writers || len(p.tries(t)) != tries {
				t.Fatalf("%s: %s, %d runs of the writer, tries %+v", r.State, r.Reason, len(p.fed), p.tries(t))
			}
		}
		begin := time.Now()
		order = func() error {
			if time.Since(begin) >= 10*time.Minute {
				return errDrained
			}
			return nil
		}
		ends(run(p), 1, 0)
		if took := time.Since(begin); took < 10*time.Minute || took > 10*time.Minute+5*time.Second || p.count(t, "forge.away") != 1 {
			t.Errorf("the wait ended after %s", took)
		}

		p.state = step{}
		order = func() error { // in the repair of the CI
			if len(p.fed) == 2 {
				return errDrained
			}
			return nil
		}
		ends(run(p), 2, 1)

		order = func() error { return nil }
		r := run(&late{plant: p, t: t, back: time.Now().Add(5 * time.Minute)})
		if r.State != "opened" || len(p.fed) != 2 || len(p.tries(t)) != 1 || p.file(t, "x") != "b" {
			t.Errorf("%s: %s, %d runs of the writer, tries %+v", r.State, r.Reason, len(p.fed), p.tries(t))
		}
	})
}

// A drain ends the wait for a model whose usage limit is reached, too. That wait takes no try, and the next run
// starts the same writer.
func TestADrainEndsTheWaitForTheModel(t *testing.T) {
	for name, c := range map[string]struct {
		at, tries int // the run of the writer that meets the limit, and the tries of the whole job
		plant     plant
	}{
		"the first writer": {at: 1},
		"a repair":         {at: 2, tries: 1, plant: plant{ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n"}}},
		"a second repair":  {at: 3, tries: 2, plant: plant{ci: []string{"failed", "failed", "passed"}, writes: []string{"a\n", "b\n", "c\n"}}},
	} {
		t.Run(name, func(t *testing.T) {
			unhurriedly(t, func(t *testing.T) {
				p := &c.plant
				p.start(t)
				w := &limited{builder: builder{plant: p}, at: c.at}
				run := func() Result {
					r := p.router(t)
					r.writer, r.Drain = w, func() error {
						if w.met && !w.over {
							return errDrained
						}
						return nil
					}
					r.Do(t.Context(), domain.Issue{Identifier: "1"})
					return r.Results()[0]
				}
				begin := time.Now()
				s := p.kept(t, run())
				if took := time.Since(begin); took > 5*time.Minute {
					t.Errorf("the wait ended after %s", took)
				}
				if c.tries == 0 && (s == nil || *s.Tries != 0) {
					t.Errorf("kept: %+v", s)
				}
				w.over = true
				if r := run(); r.State != "opened" || r.Reason != "" || w.runs != c.at+1 {
					t.Errorf("%s: %s, %d runs of the writer", r.State, r.Reason, w.runs)
				}
				if got := p.tries(t); c.tries > 0 && got[len(got)-1].Try != c.tries || c.tries == 0 && len(got) > 0 {
					t.Errorf("tries %+v, want %d", got, c.tries)
				}
			})
		})
	}
}

// limited is a writer that meets the usage limit of its model once.
type limited struct {
	builder
	at, runs  int
	met, over bool
}

func (l *limited) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if l.runs++; l.runs == l.at {
		l.met = true
		return ports.Outcome{}, &ports.Pause{Model: "m", Until: time.Now().Add(6 * time.Hour)}
	}
	return l.builder.Run(ctx, r)
}

// A job that is drained in each step of a model does what one does that nobody drains: the same steps, tries and
// rounds, with the same evidence. The same holds when the order comes between a try that is taken and its writer.
func TestADrainInEachStepChangesNothing(t *testing.T) {
	const both = "two\ntheirs\n"
	job := func(t *testing.T, drained bool, lag int) (r *relay, runs int) {
		p := &plant{writes: []string{"one\n", "two\n", "two!\n", mark + both, both}, ci: []string{"failed", "passed"}, solves: true,
			cfg: &config.Config{Limits: config.Limits{"repair_rounds": 6}}}
		r = newRelay(t, p)
		theirs := false
		p.clash = func() bool { // after the repair of the CI
			if len(p.heads) > 1 && !theirs {
				theirs = true
				p.push(t, "main", "x", "theirs\n")
			}
			return theirs && p.merges()
		}
		r.says = func(review int) contract.Evidence {
			return contract.Evidence{Name: "review", Result: map[bool]string{true: "failed", false: "passed"}[review == 1], Summary: "too slow"}
		}
		if drained {
			r.on = func(step string) {
				if step != "" {
					r.order, r.lag = errDrained, lag
				}
			}
		}
		for runs = 1; ; runs++ {
			switch got := r.once(t.Context(), t); {
			case got.State == "opened" && got.Reason == "":
				return r, runs
			case got.State != "waiting" || runs > 20:
				t.Fatalf("run %d, %s: %s, after %q", runs, got.State, got.Reason, r.steps)
			}
		}
	}
	want, _ := job(t, false, 0)
	if len(want.wrote) != 5 || len(want.tries(t)) != 4 {
		t.Fatalf("%q, tries %+v", want.steps, want.tries(t))
	}
	for name, c := range map[string]struct{ lag, runs int }{"in the step": {0, 8}, "after a try is taken": {1, 3}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, runs := job(t, true, c.lag)
			if runs < c.runs {
				t.Errorf("only %d runs", runs)
			}
			if !slices.Equal(got.steps, want.steps) {
				t.Errorf("the steps\n%q, want\n%q", got.steps, want.steps)
			}
			if !reflect.DeepEqual(got.seen, want.seen) {
				t.Errorf("the gate got\n%+v, want\n%+v", got.seen, want.seen)
			}
			// A try that is given back stays in the log, and the next one has its number.
			if a, b := got.tries(t), want.tries(t); a[len(a)-1] != b[len(b)-1] || c.lag == 0 && !slices.Equal(a, b) {
				t.Errorf("tries\n%+v, want\n%+v", a, b)
			}
			if a, b := got.count(t, "round"), want.count(t, "round"); a != b {
				t.Errorf("%d rounds, want %d", a, b)
			}
			if got.file(t, "x") != want.file(t, "x") || !slices.Equal(got.c.fed, want.c.fed) {
				t.Errorf("x is %q, the writers heard\n%q, want\n%q", got.file(t, "x"), got.c.fed, want.c.fed)
			}
		})
	}
}

// Kept work may not fit the newest base. Its reason still counts, and a conflict that is solved anew takes a new try.
func TestKeptWorkThatDoesNotFitAnyMore(t *testing.T) {
	t.Run("refused by the review", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
		d.says = []string{"too slow"}
		r, _ := d.once(t, "review 1")
		d.waits(t, r, 0)
		d.push(t, "main", "x", "theirs\n")
		if r, steps := d.once(t, ""); r.State != "opened" || steps != "write 1, test 1, review 1" || len(d.tries(t)) != 1 {
			t.Fatalf("%s: %s, it did %s, tries %+v", r.State, r.Reason, steps, d.tries(t))
		}
		if !strings.Contains(d.feeds[0], "too slow") || d.sources[0] != "theirs\n" || d.file(t, "x") != "two" {
			t.Errorf("the next writer began with %q and heard %q", d.sources[0], d.feeds[0])
		}
	})
	t.Run("a solved conflict", func(t *testing.T) {
		t.Parallel()
		d := &drains{plant: clashing(t, &plant{writes: []string{"ours\n", "ours\ntheirs\n", "all\n"}})}
		r, _ := d.once(t, "write 2")
		d.waits(t, r, 1)
		d.push(t, "main", "x", "newer\n")
		if r, steps := d.once(t, ""); r.State != "opened" || r.Reason != "" || steps != "write 1, test 1, review 1" || len(d.tries(t)) != 2 || d.file(t, "x") != "all" {
			t.Errorf("%s: %s, it did %s, tries %+v", r.State, r.Reason, steps, d.tries(t))
		}
	})
}
