package router

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// pair is a job for the repos a/app and a/web, in this order.
type pair struct {
	*drains
	both   two
	plan   contract.Plan
	refuse string // the repo whose change the review refuses
}

func newPair(t *testing.T, writes ...string) *pair {
	t.Helper()
	d := newDrains(t, &plant{writes: writes})
	p := &pair{drains: d, both: two{d.plant, map[string]*plant{"a/app": d.plant, "a/web": {}}}}
	p.both.of["a/web"].start(t)
	p.plan, _, _ = d.plant.Plan(t.Context(), ports.PlanIn{})
	p.plan.Changes = append(p.plan.Changes, contract.Change{Repo: "a/web", Files: []string{"x"}})
	return p
}

type pairReviewer struct{ *pair }

func (p pairReviewer) Check(_ context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	p.step("review")
	if in.Repo == p.refuse {
		return []contract.Evidence{{Name: "review", Result: "failed", Summary: "too slow"}}, contract.Usage{}, nil
	}
	return []contract.Evidence{{Name: "review", Result: "passed"}}, contract.Usage{}, nil
}

func (p *pair) once(ctx context.Context, t *testing.T, at string) (Result, string) {
	t.Helper()
	p.at, p.steps, p.sources, p.feeds = at, nil, nil, nil
	p.order.Store(false)
	r := p.router(t)
	r.forge, r.planner, r.route.To.Repos = p.both, given{p.plan}, []string{"a/app", "a/web"}
	r.checks[1] = pairReviewer{p}
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0], strings.Join(p.drains.steps, ", ")
}

// peek is a copier that also shows the folder of its writer at the end of each run.
type peek struct {
	*copier
	look func(run int, source string)
}

func (p peek) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	o, err := p.copier.Run(ctx, r)
	p.look(len(p.seen), r.Source)
	return o, err
}

// The run can be over before its last step is. So what is finished is on disk soon after the order, while that
// step still works.
func TestFinishedWorkIsStoredWhenADrainBegins(t *testing.T) {
	steps := func(t *testing.T, p *plant) (string, []byte) {
		t.Helper()
		all := p.steps(t)
		if len(all) != 1 {
			t.Fatalf("%d saved steps", len(all))
		}
		b, err := os.ReadFile(all[0])
		if err != nil {
			t.Fatal(err)
		}
		return all[0], b
	}
	t.Run("the writer of the next repo", func(t *testing.T) {
		unhurriedly(t, func(t *testing.T) {
			p := newPair(t, "one\n", "two\n", "three\n")
			var file string
			var early []byte
			p.then = func(step string) {
				if step == "write 2" {
					time.Sleep(3 * drainLook)
					file, early = steps(t, p.plant)
				}
			}
			r, _ := p.once(t.Context(), t, "write 2")
			p.waits(t, r, 0)
			if err := os.WriteFile(file, early, 0o600); err != nil { // as if the run had ended in the writer
				t.Fatal(err)
			}
			p.then = nil
			if r, did := p.once(t.Context(), t, ""); r.State != "opened" || did != "write 1, test 1, review 1" {
				t.Errorf("%s: %s, it did %s", r.State, r.Reason, did)
			}
		})
	})
	t.Run("the next writer of the same repo", func(t *testing.T) {
		unhurriedly(t, func(t *testing.T) {
			c := &copier{builder: builder{plant: &plant{writes: []string{"1\n", "2\n"}}}, verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: "no"}}}
			lists(t, true, c, nil)
			var order atomic.Bool
			looked := false
			w := peek{c, func(run int, source string) {
				if run != 2 {
					return
				}
				order.Store(true)
				time.Sleep(3 * drainLook)
				if _, early := steps(t, c.plant); !strings.Contains(string(early), `"patch":`) || !strings.Contains(string(early), `"paid":true`) {
					t.Errorf("saved: %s", early)
				}
				files, err := contents(source)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range secretFiles {
					if _, there := files[f]; there {
						t.Errorf("the writer can see %s now", f)
					}
				}
				looked = true
			}}
			r := c.router(t)
			r.writer, r.planner, r.checks = w, c, []ports.Check{c}
			r.Drain = func() error {
				if order.Load() {
					return errDrained
				}
				return nil
			}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if !looked {
				t.Fatalf("%+v", r.Results())
			}
		})
	})
}

// What a drain left stays until a run comes to it, also when the runs before it fail or wait for another reason.
func TestKeptWorkOutlivesARunThatDoesNotComeToIt(t *testing.T) {
	t.Run("the forge is away before the last repair", func(t *testing.T) {
		unhurriedly(t, func(t *testing.T) {
			p := &plant{ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n", "c\n"}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 1}}}
			p.start(t)
			run := func(at int) Result {
				r := p.router(t)
				r.Drain = func() error {
					if len(p.fed) == at {
						return errDrained
					}
					return nil
				}
				r.Do(t.Context(), domain.Issue{Identifier: "1"})
				return r.Results()[0]
			}
			if s := p.kept(t, run(2)); s == nil || len(s.Units) != 1 {
				t.Fatalf("kept: %+v", s)
			}
			p.state = step{n: 1 << 30, err: err503}
			if r := run(-1); r.State != "failed" {
				t.Fatalf("%s: %s", r.State, r.Reason)
			}
			p.state = step{}
			if r := run(-1); r.State != "opened" || len(p.fed) != 2 || p.file(t, "x") != "b" {
				t.Errorf("%s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
			}
		})
	})
	t.Run("the forge is away before the requests", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
		r, _ := d.once(t, "write 1")
		d.waits(t, r, 0)
		d.base = step{n: 1 << 30, err: err503}
		if r, steps := d.once(t, ""); r.State != "failed" || steps != "" {
			t.Fatalf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
		d.base = step{}
		if r, steps := d.once(t, ""); r.State != "opened" || steps != "review 1" {
			t.Errorf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
	})
	t.Run("another request holds its files", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}, scheduler: &leases{}})
		forge := &shelf{plant: d.plant, other: "open"}
		run := func(at string) (Result, string) {
			d.at, d.steps = at, nil
			d.order.Store(false)
			r := d.router(t)
			r.forge, r.route.HoldOverlap = forge, true
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			return r.Results()[0], strings.Join(d.steps, ", ")
		}
		r, _ := run("write 1")
		d.waits(t, r, 0)
		if _, err := d.router(t).ledger.Opened(ledger.Request{Repo: "a/app", ID: "7", Where: ledger.Print(d.repo), Ticket: "T-7", URL: "https://forge.example/7", Files: []string{"x"}}); err != nil {
			t.Fatal(err)
		}
		if r, steps := run(""); r.State != "waiting" || !strings.Contains(r.Reason, overlaps) || steps != "" {
			t.Fatalf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
		forge.other = "closed"
		if r, steps := run(""); r.State != "opened" || steps != "review 1" {
			t.Errorf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
	})
	// Or a change that breaks a check each time would block its ticket for ever.
	t.Run("but not when it was taken up", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
		r, _ := d.once(t, "test 1")
		d.waits(t, r, 0)
		f := d.router(t)
		f.Drain, f.checks[1] = nil, crashing{}
		if f.Do(t.Context(), domain.Issue{Identifier: "1"}); f.Results()[0].State != "failed" || len(d.plant.steps(t)) != 0 {
			t.Errorf("%+v, on disk: %v", f.Results(), d.plant.steps(t))
		}
	})
}

type crashing struct{}

func (crashing) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	return nil, contract.Usage{}, errors.New("it broke")
}

// cutWriter ends well, and at the same moment the time of the run is over.
type cutWriter struct {
	builder
	at  int
	cut func()
}

func (c *cutWriter) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	o, err := c.builder.Run(ctx, r)
	if len(c.fed) == c.at && c.cut != nil {
		c.cut()
	}
	return o, err
}

func TestAWriterThatEndsWithTheTimeIsNotPaidTwice(t *testing.T) {
	for name, c := range map[string]struct {
		p         *plant
		at, tries int
	}{
		"the first writer": {&plant{writes: []string{"one\n", "two\n"}}, 1, 0},
		"a repair":         {&plant{writes: []string{"one\n", "two\n", "three\n"}, ci: []string{"failed", "passed"}}, 2, 1},
		"a conflict":       {&plant{writes: []string{"ours\n", "ours\ntheirs\n", "again\n"}, solves: true}, 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.p.solves {
				clashing(t, c.p)
			} else {
				c.p.start(t)
			}
			var order error
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := &cutWriter{builder{plant: c.p}, c.at, func() { order = errDrained; cancel() }}
			run := func(ctx context.Context) Result {
				r := c.p.router(t)
				r.writer, r.Drain = w, func() error { return order }
				r.Do(ctx, domain.Issue{Identifier: "1"})
				return r.Results()[0]
			}
			if s := c.p.kept(t, run(ctx)); s == nil || len(s.Units) != 1 {
				t.Fatalf("kept: %+v", s)
			}
			order, w.cut = nil, nil
			if r := run(t.Context()); r.State != "opened" || r.Reason != "" || len(c.p.fed) != c.at || len(c.p.tries(t)) != c.tries {
				t.Errorf("%s: %s, %d runs of the writer, tries %+v", r.State, r.Reason, len(c.p.fed), c.p.tries(t))
			}
		})
	}
}

// A run that goes on after a drain and is killed leaves what it got from there.
func TestAKillAfterADrainLosesNothingMore(t *testing.T) {
	t.Run("the other repo", func(t *testing.T) {
		t.Parallel()
		p := newPair(t, "one\n", "two\n", "three\n", "four\n")
		r, _ := p.once(t.Context(), t, "write 2")
		p.waits(t, r, 0)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p.refuse, p.then = "a/web", func(step string) {
			if step == "write 1" {
				cancel()
			}
		}
		if _, steps := p.once(ctx, t, ""); steps != "review 1, write 1" {
			t.Fatal(steps)
		}
		p.refuse, p.then = "", nil
		if r, steps := p.once(t.Context(), t, ""); r.State != "opened" || steps != "write 1, test 1, review 1" || !strings.Contains(p.feeds[0], "too slow") || len(p.tries(t)) != 1 {
			t.Errorf("%s: %s, it did %s, tries %+v", r.State, r.Reason, steps, p.tries(t))
		}
	})
	t.Run("the tests of the tester", func(t *testing.T) {
		t.Parallel()
		r := newRelay(t, &plant{writes: []string{"two\n"}})
		r.on = func(step string) {
			if step == "tester" {
				r.order = errDrained
			}
		}
		r.kept(t, r.once(t.Context(), t))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.on = func(step string) {
			if step == "writer" {
				cancel()
			}
		}
		r.c.change = func(int, string) error { return ctx.Err() }
		r.once(ctx, t)
		r.on, r.c.change = nil, nil
		if got := r.once(t.Context(), t); got.State != "opened" || len(r.asked) != 1 {
			t.Errorf("%s: %s, %d runs of the tester", got.State, got.Reason, len(r.asked))
		}
	})
}

// modelOf is the model of every role.
type modelOf string

func (m modelOf) Worker(string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Model: string(m)}, nil
}

// Checks that passed count for one program and its settings, and finished work for one writer.
func TestKeptWorkCountsForWhatMadeIt(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Router)
		steps  string
	}{
		"nothing new":              {func(*Router) {}, "review 1"},
		"another program":          {func(r *Router) { r.program = "newer" }, "test 1, review 1"},
		"another writer":           {func(r *Router) { r.models = modelOf("m/two") }, "write 1, test 1, review 1"},
		"both of them":             {func(r *Router) { r.program, r.models = "newer", modelOf("m/two") }, "write 1, test 1, review 1"},
		"a project that goes dark": {func(r *Router) { r.route.Mode = "dark" }, "test 1, review 1"},
		"nobody knows more":        {func(r *Router) { r.guide = "another text for the writer" }, "review 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
			run := func(at string, change func(*Router)) (Result, string) {
				d.at, d.steps = at, nil
				d.order.Store(false)
				r := d.router(t)
				r.program, r.models = "older", modelOf("m/one")
				change(r)
				r.Do(t.Context(), domain.Issue{Identifier: "1"})
				return r.Results()[0], strings.Join(d.steps, ", ")
			}
			r, _ := run("test 1", func(*Router) {})
			d.waits(t, r, 0)
			if r, steps := run("", c.change); r.State != "opened" || steps != c.steps {
				t.Errorf("%s: %s, it did %s, want %s", r.State, r.Reason, steps, c.steps)
			}
		})
	}

	// An old request keeps the print of its time, so only the work itself can say which settings it is for.
	t.Run("a conflict under other settings", func(t *testing.T) {
		t.Parallel()
		const both = "ours\ntheirs\n"
		d := &drains{plant: clashing(t, &plant{writes: []string{"ours\n", both, "again\n"}, then: func() {}})}
		d.once(t, "")
		d.push(t, "main", "x", "theirs\n")
		mend := func(at string) (Result, string) {
			t.Helper()
			d.at, d.steps = at, nil
			d.order.Store(false)
			if _, err := d.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": "open", "conflict": true}); err != nil {
				t.Fatal(err)
			}
			r := d.router(t)
			if err := r.Mend(t.Context(), func() (func(), bool) { return func() {}, true }); err != nil {
				t.Fatal(err)
			}
			return r.Results()[0], strings.Join(d.steps, ", ")
		}
		r, _ := mend("write 1")
		d.waits(t, r, 1)
		d.cfg.Features["tests"] = config.Feature{On: true, Settings: map[string]any{"stricter": true}}
		if r, steps := mend(""); r.State != "opened" || steps != "test 1, review 1" {
			t.Errorf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
	})
}

// roles gives each role a model with its own name.
type roles struct{}

func (roles) Worker(role string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Model: role}, nil
}

// Whether a repair is kept is asked before its plan is read again, and that plan can name another writer.
func TestAKeptRepairKnowsTheWriterOfItsPlan(t *testing.T) {
	p := &plant{cfg: &config.Config{Models: map[string]config.Model{"docs-writer": {}}}}
	p.start(t)
	p.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"profiles": map[string]any{"docs": "docs-writer"}}}
	r := p.router(t)
	r.models = roles{}
	j := r.job("T-1")
	j.profile, j.box = "writer", &box{Plan: contract.Plan{Profile: "docs"}}
	for model, kept := range map[string]bool{"docs-writer": true, "writer": false} {
		j.left = &saved{Units: []*effort{{Repo: "a/app", Head: "1", Model: model}}}
		if got := j.leftOf("a/app", "1", false) != nil; got != kept {
			t.Errorf("work of %s: %v", model, got)
		}
	}
}

// The clone of one repo is broken, so nobody can say whether its patch holds a secret. The other one is kept.
func TestWorkThatCannotBeKeptTakesNoOtherWithIt(t *testing.T) {
	p := &plant{}
	p.start(t)
	r := p.router(t)
	j := r.job("T-1")
	j.ticket.Key, j.print, j.saving, j.tmp = "T-1", "abc", true, t.TempDir()
	j.did = map[string]*effort{
		"a/app": {Repo: "a/app", Base: "1", Patch: []byte("p"), unit: &unit{repo: "a/app", clone: filepath.Join(p.dir, "nowhere")}},
		"a/web": {Repo: "a/web", Base: "2", Patch: []byte("q"), clean: true},
	}
	if err := j.saveWork(t.Context()); err == nil || !strings.Contains(err.Error(), "the writer in a/app is not saved") {
		t.Error(err)
	}
	if s, err := r.savedStep("T-1"); err != nil || s == nil || len(s.Units) != 1 || s.Units[0].Repo != "a/web" {
		t.Errorf("%+v, %v", s, err)
	}
}

// The checks of an update of a bot have the same names as all others, or its kept work asks the tests like a model.
func TestTheRouterOfAnUpdateKnowsItsChecks(t *testing.T) {
	r := newDrains(t, &plant{}).router(t)
	r.program = "p"
	if n := r.only("a/app"); !slices.Equal(n.checkNames(), r.checkNames()) || n.asksModel(0) || n.program != "p" {
		t.Errorf("%q, want %q; the program is %q", n.checkNames(), r.checkNames(), n.program)
	}
}

// A writer that breaks takes a try, also when a drain begins before the next one.
func TestADrainInThePauseGivesNoTryBack(t *testing.T) {
	unhurriedly(t, func(t *testing.T) {
		p := &plant{build: step{n: 1 << 30, err: errors.New("broke")}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 1}}}
		p.start(t)
		run := func() Result {
			r, was := p.router(t), len(p.tries(t))
			r.Drain = func() error {
				if len(p.tries(t)) > was {
					return errDrained
				}
				return nil
			}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			return r.Results()[0]
		}
		if s := p.kept(t, run()); s == nil || *s.Tries != 1 {
			t.Fatalf("kept: %+v", s)
		}
		if r := run(); r.State != "failed" || len(p.fed) != 2 {
			t.Errorf("%s: %s, %d runs of the writer", r.State, r.Reason, len(p.fed))
		}
	})
}

type refuser struct{ *drains }

func (r refuser) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	r.step("review")
	return []contract.Evidence{{Name: "review", Result: "failed", Summary: "no"}}, contract.Usage{}, nil
}

// Two refusals in a row ask for another plan, and the same patch again ends the job. Both count over a drain.
func TestADrainForgetsNoRefusal(t *testing.T) {
	for name, writes := range map[string][]string{"in a row": {"one\n", "two\n", "three\n", "four\n"}, "of the same patch": {"one\n"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			job := func(at string) (Result, string, int) {
				d := newDrains(t, &plant{writes: writes, gates: rules{}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 3}}})
				var steps []string
				for {
					d.at, d.steps = at, nil
					d.order.Store(false)
					r := d.router(t)
					r.route.RepeatStop, r.checks = len(writes) == 1, []ports.Check{drainTests{d}, refuser{d}}
					r.Do(t.Context(), domain.Issue{Identifier: "1"})
					for _, s := range d.steps {
						steps = append(steps, strings.Fields(s)[0])
					}
					if got := r.Results()[0]; got.State != "waiting" {
						return got, strings.Join(steps, " "), d.count(t, "replan")
					} else if at == "" {
						t.Fatalf("%+v", got)
					}
					at = ""
				}
			}
			want, steps, plans := job("")
			for _, at := range []string{"write 1", "review 1", "write 2"} {
				if got, did, n := job(at); got.State != want.State || got.Reason != want.Reason || did != steps || n != plans {
					t.Errorf("drained in %s: %s: %s, %d other plans, it did %s\nwant %s: %s, %d, %s", at, got.State, got.Reason, n, did, want.State, want.Reason, plans, steps)
				}
			}
		})
	}
}

// cutPlanner is cut off in its second plan.
type cutPlanner struct {
	*drafts
	cut func()
}

func (c cutPlanner) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if len(c.asked) == 1 {
		c.cut()
		return contract.Plan{}, contract.Usage{Measured: true}, errors.New("cut")
	}
	return c.drafts.Plan(ctx, in)
}

// A plan that did not work stays thrown away, and the next planner still hears of it.
func TestADrainBringsNoOldPlanBack(t *testing.T) {
	p := &plant{gates: rules{}}
	p.start(t)
	d := &drafts{files: []string{"y", "x"}}
	var order error
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := func(ctx context.Context, by ports.Planner) Result {
		r := p.router(t)
		r.planner, r.Drain = by, func() error { return order }
		r.Do(ctx, domain.Issue{Identifier: "1"})
		return r.Results()[0]
	}
	if s := p.kept(t, run(ctx, cutPlanner{d, func() { order = errDrained; cancel() }})); s == nil || s.Plans != 1 {
		t.Fatalf("kept: %+v", s)
	}
	order = nil
	if r := run(t.Context(), d); r.State != "opened" || len(p.fed) != 3 || len(d.asked) != 2 || !strings.Contains(d.asked[1], "outside the plan") {
		t.Errorf("%s: %s, %d runs of the writer, the planners heard %q", r.State, r.Reason, len(p.fed), d.asked)
	}
}

// The model of the tester can copy a secret out of the repo. Then its tests are not stored, and the rest is.
func TestASecretInATestIsNotStored(t *testing.T) {
	for _, secret := range []bool{false, true} {
		p := &plant{}
		p.start(t)
		r := p.router(t)
		j := &job{Router: r, top: r, print: "p", saving: true, tries: 1, ticket: contract.Ticket{Key: "T-1"}}
		text := "grep -q done x\n"
		if secret {
			text = "export KEY=AKIA" + strings.Repeat("Q", 16) + "\n"
		}
		j.wrote = &testsFor{Repos: []string{"a/app"}, Probes: []probe{{Repo: "a/app", File: "t.sh", Content: text}}}
		if err := j.keepWork(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := r.savedStep("T-1")
		if err != nil || s == nil || *s.Tries != 1 || (s.Tests == nil) != secret {
			t.Errorf("secret %v: %+v, %v", secret, s, err)
		}
	}
}

// A drain can also begin during the look at the newest base, and the run can be over before that look is.
func TestTheLookAtTheNewestBaseIsNeverStored(t *testing.T) {
	p := &plant{}
	p.start(t)
	j := p.router(t).job("T-1")
	j.ticket.Key, j.print, j.tmp = "T-1", "print", t.TempDir()
	j.did = map[string]*effort{"a/app": {Repo: "a/app", Base: "base", clean: true, unit: &unit{repo: "a/app", joined: true}}}
	stored := func() int {
		t.Helper()
		if err := j.keepWork(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := j.savedStep("T-1")
		if err != nil {
			t.Fatal(err)
		} else if s == nil {
			return 0
		}
		return len(s.Units)
	}
	if n := stored(); n != 0 {
		t.Error("it stored files that no writer made")
	}
	j.did["a/app"].unit.joined = false
	if n := stored(); n != 1 {
		t.Error("control: the work of a writer is not stored")
	}
}

// levels remembers with which level each request was opened.
type levels struct {
	yes
	seen *[]string
}

func (l levels) Opened(_ context.Context, o ports.Opened) (ports.Decision, error) {
	*l.seen = append(*l.seen, o.Level)
	return ports.Decision{}, nil
}

// A dark project can fall back to a person at any time, and a job that goes on after a drain follows what holds now.
func TestAKeptJobFollowsTheModeOfNow(t *testing.T) {
	for now, want := range map[bool]string{true: "auto_now", false: "propose"} {
		t.Run(want, func(t *testing.T) {
			var seen []string
			d := newDrains(t, &plant{writes: []string{"one\n"}, gates: levels{seen: &seen}})
			run := func(at string, dark bool) (Result, string) {
				d.at, d.steps = at, nil
				d.order.Store(false)
				r := d.router(t)
				r.route.Autonomy, r.route.Mode, r.route.Dark = "auto", "dark", dark
				r.Do(t.Context(), domain.Issue{Identifier: "1"})
				return r.Results()[0], strings.Join(d.steps, ", ")
			}
			r, _ := run("write 1", true)
			d.waits(t, r, 0)
			if r, steps := run("", now); r.State != "opened" || steps != "review 1" || !slices.Equal(seen, []string{want}) {
				t.Errorf("%s: %s, it did %s, and the levels are %q", r.State, r.Reason, steps, seen)
			}
		})
	}
}
