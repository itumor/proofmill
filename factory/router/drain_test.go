package router

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// drains is a plant that knows which steps ran, and in which somebody drains the run.
type drains struct {
	*plant
	at      string // the step, with its number in this run, such as "write 1"
	order   error
	steps   []string
	says    []string // why the reviewer refuses each patch, one text for each review; after them it refuses none
	reviews int
	sources []string // x as each writer of this run found it
	feeds   []string
	then    func(step string) // runs in the middle of each step
	news    func()            // moves the base
}

func (d *drains) step(name string) {
	n := 1
	for _, s := range d.steps {
		if strings.HasPrefix(s, name+" ") {
			n++
		}
	}
	name += " " + string(rune('0'+n))
	d.steps = append(d.steps, name)
	if name == d.at {
		d.order = errors.New("somebody drains the run")
	}
	if d.then != nil {
		d.then(name)
	}
}

type drainPlanner struct{ *drains }

func (d drainPlanner) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	d.step("plan")
	return d.plant.Plan(ctx, in)
}

type drainWriter struct {
	ports.Sandbox
	*drains
}

func (d drainWriter) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	d.step("write")
	x, _ := os.ReadFile(filepath.Join(r.Source, "x"))
	d.sources, d.feeds = append(d.sources, string(x)), append(d.feeds, r.Feedback)
	if ctx.Err() != nil {
		return ports.Outcome{}, ctx.Err()
	}
	o, err := builder{plant: d.plant}.Run(ctx, r)
	if y, bad := os.ReadFile(filepath.Join(r.Source, "y")); bad == nil && err == nil { // it keeps what the base brought
		err = os.WriteFile(filepath.Join(r.Result, "y"), y, 0o644)
	}
	return o, err
}

type drainTests struct{ *drains }

func (d drainTests) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	d.step("test")
	return []contract.Evidence{{Name: "unit", Result: "passed"}}, contract.Usage{}, nil
}

type drainReviewer struct{ *drains }

func (d drainReviewer) Check(ctx context.Context, _ ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	d.step("review")
	if ctx.Err() != nil {
		return nil, contract.Usage{}, ctx.Err()
	}
	if d.reviews++; d.reviews <= len(d.says) && d.says[d.reviews-1] != "" {
		return []contract.Evidence{{Name: "review", Result: "failed", Summary: d.says[d.reviews-1], Findings: `["found"]`}}, contract.Usage{}, nil
	}
	return []contract.Evidence{{Name: "review", Result: "passed"}}, contract.Usage{}, nil
}

func (d *drains) router(t *testing.T) *Router {
	r := d.plant.router(t)
	r.planner, r.writer = drainPlanner{d}, drainWriter{drains: d}
	r.checks, r.named = []ports.Check{drainTests{d}, drainReviewer{d}}, []string{"tests unit", "review_agent review"}
	r.Drain = func() error { return d.order }
	return r
}

// cut is one run, whose time limit is over in the step at.
func (d *drains) cut(t *testing.T, at string) (Result, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	then := d.then
	defer func() { d.then = then }()
	d.then = func(step string) {
		if then != nil {
			then(step)
		}
		if step == at {
			cancel()
		}
	}
	d.at, d.order, d.steps, d.sources, d.feeds = at, nil, nil, nil, nil
	r := d.router(t)
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0], strings.Join(d.steps, ", ")
}

// once is one run, which is drained in the step at, or not when that is empty. It returns the steps too.
func (d *drains) once(t *testing.T, at string) (Result, string) {
	t.Helper()
	d.at, d.order, d.steps, d.sources, d.feeds = at, nil, nil, nil, nil
	r := d.router(t)
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0], strings.Join(d.steps, ", ")
}

func newDrains(t *testing.T, p *plant) *drains {
	t.Helper()
	p.start(t)
	return &drains{plant: p}
}

func (d *drains) waits(t *testing.T, r Result, tries int) {
	t.Helper()
	if r.State != "waiting" || !strings.Contains(r.Reason, "somebody drains the run") {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	if n := d.count(t, "job.failed") + d.count(t, "job.refused"); n != 0 {
		t.Error(n, "failures in the log")
	}
	if got := d.tries(t); len(got) != tries {
		t.Errorf("tries: %+v", got)
	}
}

func TestADrainedJobFinishesItsStep(t *testing.T) {
	for at, c := range map[string]struct {
		says    []string
		first   string // the steps of the run that is drained
		next    string // and of the one after it
		feed    string // what its first writer hears
		drained bool
	}{
		"plan 1":   {first: "plan 1", next: "write 1, test 1, review 1", drained: true},
		"write 1":  {first: "plan 1, write 1, test 1", next: "review 1", drained: true},
		"test 1":   {first: "plan 1, write 1, test 1", next: "review 1", drained: true},
		"review 1": {says: []string{"too slow"}, first: "plan 1, write 1, test 1, review 1", next: "write 1, test 1, review 1", feed: "too slow", drained: true},
		"review 2": {says: []string{"too slow"}, first: "plan 1, write 1, test 1, review 1, write 2, test 2, review 2"}, // nothing is left for a model
	} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
			d.says = c.says
			r, steps := d.once(t, at)
			if steps != c.first {
				t.Errorf("the drained run did %s, want %s", steps, c.first)
			}
			if !c.drained {
				if r.State != "opened" {
					t.Errorf("%s: %s", r.State, r.Reason)
				}
				return
			}
			d.waits(t, r, 0)
			if r, steps = d.once(t, ""); r.State != "opened" || steps != c.next {
				t.Errorf("the next run: %s: %s, it did %s, want %s", r.State, r.Reason, steps, c.next)
			}
			if c.feed != "" && (!strings.Contains(d.feeds[0], c.feed) || d.sources[0] != "one\n" || len(d.tries(t)) != 1) {
				t.Errorf("the next writer began with %q and heard %q, tries %+v", d.sources[0], d.feeds[0], d.tries(t))
			}
			if s := d.plant.steps(t); len(s) != 0 {
				t.Error("left on disk:", s)
			}
		})
	}

	// A step that fails is not tried again, and its try is not used.
	t.Run("a writer that breaks", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{build: step{n: 1, err: errors.New("broke")}})
		r, steps := d.once(t, "write 1")
		if d.waits(t, r, 0); steps != "plan 1, write 1" {
			t.Error(steps)
		}
		if r, steps = d.once(t, ""); r.State != "opened" || steps != "write 1, test 1, review 1" {
			t.Errorf("%s: %s, %s", r.State, r.Reason, steps)
		}
	})

	// The time limit cancels a step. That is no failure either, and what the writer made before it stays.
	t.Run("a reviewer that is cut off", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		d.then = func(step string) {
			if step == "review 1" {
				cancel()
			}
		}
		d.at = "review 1"
		router := d.router(t)
		router.Do(ctx, domain.Issue{Identifier: "1"})
		d.waits(t, router.Results()[0], 0)
		d.then = nil
		if r, steps := d.once(t, ""); r.State != "opened" || steps != "review 1" {
			t.Errorf("%s: %s, %s", r.State, r.Reason, steps)
		}
	})
}

func TestTheNextRunSkipsTheFinishedStep(t *testing.T) {
	afterWriter := func(t *testing.T, p *plant) *drains {
		t.Helper()
		d := newDrains(t, p)
		r, _ := d.once(t, "write 1")
		d.waits(t, r, 0)
		return d
	}
	goesOn := func(t *testing.T, d *drains, want, x string) {
		t.Helper()
		if r, steps := d.once(t, ""); r.State != "opened" || steps != want {
			t.Fatalf("%s: %s, it did %q, want %q", r.State, r.Reason, steps, want)
		}
		if got := d.file(t, "x"); got != strings.TrimSpace(x) {
			t.Errorf("x is %q", got)
		}
	}

	t.Run("the same base", func(t *testing.T) {
		t.Parallel()
		d := afterWriter(t, &plant{writes: []string{"one\n", "two\n"}})
		r, steps := d.once(t, "review 1") // drained again, in the step that is left
		if r.State != "opened" || steps != "review 1" || d.file(t, "x") != "one" {
			t.Errorf("%s: %s, %s", r.State, r.Reason, steps)
		}
		if got := d.resumed(t); len(got) != 1 || !strings.Contains(got[0], `"step":"checks"`) {
			t.Error("resume:", got)
		}
	})
	t.Run("a file that is there already", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}})
		d.push(t, "main", "x", "old\n")
		r, _ := d.once(t, "write 1")
		d.waits(t, r, 0)
		goesOn(t, d, "review 1", "one\n")
	})
	t.Run("several repos", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n", "three\n"}})
		both := two{d.plant, map[string]*plant{"a/app": d.plant, "a/web": {}}}
		both.of["a/web"].start(t)
		plan, _, _ := d.plant.Plan(t.Context(), ports.PlanIn{})
		plan.Changes = append(plan.Changes, contract.Change{Repo: "a/web", Files: []string{"x"}})
		run := func(at, want, state string) {
			t.Helper()
			d.at, d.order, d.steps = at, nil, nil
			r := d.router(t)
			r.forge, r.planner, r.route.To.Repos = both, given{plan}, []string{"a/app", "a/web"}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if got := r.Results()[0]; got.State != state || strings.Join(d.steps, ", ") != want {
				t.Fatalf("%s: %s, it did %q", got.State, got.Reason, d.steps)
			}
		}
		run("review 1", "write 1, test 1, review 1", "waiting")
		run("write 1", "write 1, test 1", "waiting") // the first repo is ready, also its review
		run("", "review 1", "opened")
		if one, two := d.file(t, "x"), both.of["a/web"].file(t, "x"); one != "one" || two != "two" {
			t.Errorf("%q and %q", one, two)
		}
	})
	t.Run("the update of a bot", func(t *testing.T) {
		t.Parallel()
		d := newYard(t)
		var order error
		reviews := 0
		var rig func(r *Router)
		rig = func(r *Router) {
			r.Drain = func() error { return order }
			r.checks = []ports.Check{counts{&reviews}}
		}
		write := d.write
		d.write = func(run int, files map[string]string) {
			write(run, files)
			order = errors.New("somebody drains the run")
		}
		if got := d.look(t, rig); len(got) != 1 || got[0].State != "waiting" || len(d.started) != 1 || reviews != 0 {
			t.Fatalf("%+v, %d writers, %d reviews", got, len(d.started), reviews)
		}
		order = nil
		if got := d.look(t, rig); len(got) != 1 || got[0].State != "opened" || len(d.started) != 1 || reviews != 1 {
			t.Fatalf("%+v, %d writers, %d reviews", got, len(d.started), reviews)
		}
	})
	t.Run("drained before it goes on", func(t *testing.T) {
		t.Parallel()
		d := afterWriter(t, &plant{writes: []string{"one\n", "two\n"}})
		for range 2 {
			d.steps = nil
			r := d.router(t) // the order still holds
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if d.waits(t, r.Results()[0], 0); len(d.steps) != 0 {
				t.Error("it did", d.steps)
			}
		}
		goesOn(t, d, "review 1", "one\n")
	})
	t.Run("another base that fits", func(t *testing.T) { // what was checked on the old one does not count
		t.Parallel()
		d := afterWriter(t, &plant{writes: []string{"one\n", "two\n"}})
		d.push(t, "main", "y", "more\n")
		goesOn(t, d, "test 1, review 1", "one\n")
		if d.file(t, "y") != "more" {
			t.Error("the change is not on the newest base")
		}
	})
	t.Run("another base that does not fit", func(t *testing.T) {
		t.Parallel()
		d := afterWriter(t, &plant{writes: []string{"one\n", "two\n"}})
		d.push(t, "main", "x", "theirs\n")
		goesOn(t, d, "write 1, test 1, review 1", "two\n")
	})
	t.Run("another text of the settings", func(t *testing.T) {
		t.Parallel()
		d := afterWriter(t, &plant{writes: []string{"one\n", "two\n"}})
		d.cfg.Limits = config.Limits{"repair_rounds": 2}
		goesOn(t, d, "write 1, test 1, review 1", "two\n")
	})
	t.Run("a patch with a secret is not saved", func(t *testing.T) {
		t.Parallel()
		key := "AKIA" + strings.Repeat("Q", 16)
		d := newDrains(t, &plant{writes: []string{key + "\n", "two\n"}})
		r, steps := d.once(t, "write 1")
		if d.waits(t, r, 0); steps != "plan 1, write 1" {
			t.Error(steps)
		}
		s, err := d.savedStepOf(t)
		if err != nil || len(s.Units) != 1 || s.Units[0].Patch != nil || !s.Units[0].Lost {
			t.Errorf("%+v, %v", s, err)
		}
		goesOn(t, d, "write 1, test 1, review 1", "two\n")
		if !strings.Contains(d.feeds[0], "the patch adds a AWS key") || d.sources[0] != "" || len(d.tries(t)) != 1 {
			t.Errorf("the next writer heard %q and began with %q", d.feeds[0], d.sources[0])
		}
	})
	t.Run("a repair of the CI", func(t *testing.T) {
		t.Parallel()
		p := &plant{writes: []string{"one\n", "two\n", "three\n"}, ci: []string{"failed", "passed"}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 1}}}
		d := newDrains(t, p)
		r, steps := d.once(t, "write 2") // the last try, whose writer must not be lost
		if d.waits(t, r, 1); steps != "plan 1, write 1, test 1, review 1, write 2, test 2" {
			t.Error(steps)
		}
		goesOn(t, d, "review 1", "two\n")
		if len(d.tries(t)) != 1 {
			t.Errorf("%+v", d.tries(t))
		}
	})
	t.Run("before a repair of the CI", func(t *testing.T) {
		t.Parallel()
		d := newDrains(t, &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}})
		r, steps := d.once(t, "review 1")
		if d.waits(t, r, 0); steps != "plan 1, write 1, test 1, review 1" {
			t.Error(steps)
		}
		goesOn(t, d, "write 1, test 1, review 1", "two\n")
	})
	t.Run("a conflict", func(t *testing.T) {
		t.Parallel()
		const both = "ours\ntheirs\n"
		for name, c := range map[string]struct {
			writes []string
			move   bool // the base has more news when the next run begins
			next   string
		}{
			"solved":        {writes: []string{"ours\n", both, "again\n"}, next: "review 1"},
			"another base":  {writes: []string{"ours\n", both, "again\n"}, move: true, next: "test 1, review 1"},
			"a mark stayed": {writes: []string{"ours\n", mark + both, both}, next: "write 1, test 1, review 1"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				d := &drains{plant: clashing(t, &plant{writes: c.writes})}
				r, _ := d.once(t, "write 2")
				d.waits(t, r, 1)
				if c.move {
					d.push(t, "main", "y", "more\n")
				}
				goesOn(t, d, c.next, both)
				seen, last := d.conflicts(t)
				if seen[len(seen)-1] != "solved" || last.By != "writer" || !slices.Equal(last.Files, []string{"x"}) {
					t.Errorf("%v, %+v", seen, last)
				}
				if name == "a mark stayed" && !strings.Contains(d.feeds[0], "left a conflict mark") {
					t.Errorf("the next writer heard %q", d.feeds[0])
				}
			})
		}
	})
}

// The step that a time limit cuts off runs again, and its try is not used, also when it was the last one.
func TestACutOffStepUsesNoTry(t *testing.T) {
	const both = "ours\ntheirs\n"
	rounds := func(n float64) *config.Config { return &config.Config{Limits: config.Limits{"repair_rounds": n}} }
	for name, c := range map[string]struct {
		p       *plant
		clash   bool
		drain   string // a run before the one that is cut off, which is drained in this step
		between func(*testing.T, *drains)
		then    func(d *drains, step string)
		soft    bool   // the order comes in the step at, and nothing cuts it off
		at      string // the step that is cut off
		next    string
		x       string
		tries   []int // the numbers in the records
		feed    string
	}{
		"a repair of the CI, the last try": {p: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: rounds(1)},
			at: "write 2", next: "write 1, test 1, review 1", x: "two", tries: []int{1, 1}},
		"a repair of the CI, with tries left": {p: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: rounds(3)},
			at: "write 2", next: "write 1, test 1, review 1", x: "two", tries: []int{1, 1}},
		"the writer broke before": {p: &plant{writes: []string{"one\n", "two\n", "three\n"}, ci: []string{"failed", "passed"}, cfg: rounds(2)},
			then: func(d *drains, step string) {
				if step == "write 2" {
					d.build = step1()
				}
			}, at: "write 3", next: "write 1, test 1, review 1", x: "two", tries: []int{1, 2, 2}},
		"the checks before a repair": {p: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: rounds(1)}, then: newsAfterOne,
			at: "review 2", next: "test 1, review 1, write 1, test 2, review 2", x: "two", tries: []int{1, 1}},
		"an order in the checks before a repair": {p: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: rounds(1)}, then: newsAfterOne,
			soft: true, at: "review 2", next: "test 1, review 1, write 1, test 2, review 2", x: "two", tries: []int{1, 1}},
		"a reviewer of a repair": {p: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: rounds(1)},
			at: "review 2", next: "review 1", x: "two", tries: []int{1}},
		"the next writer of a refused patch": {p: &plant{writes: []string{"one\n", "two\n"}, cfg: rounds(1)}, then: func(d *drains, _ string) { d.says = []string{"too slow"} },
			at: "write 2", next: "write 1, test 1, review 1", x: "two", tries: []int{1}, feed: "too slow"},
		"a conflict, the last try": {p: &plant{writes: []string{"ours\n", both}, cfg: rounds(1)}, clash: true,
			at: "write 2", next: "write 1, test 1, review 1", x: both, tries: []int{1, 1}},
		"a conflict whose first answer was refused": {p: &plant{writes: []string{"ours\n", mark + both, both}, cfg: rounds(2)}, clash: true,
			drain: "write 2", at: "write 1", next: "write 1, test 1, review 1", x: both, tries: []int{1, 2}, feed: "left a conflict mark"},
		"a solved conflict that does not fit any more": {p: &plant{writes: []string{"ours\n", both, "ours\nnewer\n"}, cfg: rounds(1)}, clash: true,
			drain: "write 2", between: func(t *testing.T, d *drains) { d.push(t, "main", "x", "newer\n") },
			at: "write 1", next: "write 1, test 1, review 1", x: "ours\nnewer", tries: []int{1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &drains{plant: c.p}
			if c.clash {
				clashing(t, c.p)
			} else {
				c.p.start(t)
			}
			d.news = func() { d.push(t, "main", "y", "more\n") }
			if c.then != nil {
				d.then = func(step string) { c.then(d, step) }
			}
			if c.drain != "" {
				if r, steps := d.once(t, c.drain); r.State != "waiting" {
					t.Fatalf("%s: %s, it did %s", r.State, r.Reason, steps)
				}
			}
			if c.between != nil {
				c.between(t, d)
			}
			stop := d.cut
			if c.soft {
				stop = d.once
			}
			if r, steps := stop(t, c.at); r.State != "waiting" || !strings.HasSuffix(steps, c.at) {
				t.Fatalf("%s: %s, it did %s", r.State, r.Reason, steps)
			}
			d.then = nil
			r, steps := d.once(t, "")
			if r.State != "opened" || r.Reason != "" || steps != c.next {
				t.Fatalf("the next run: %s: %s, it did %s, want %s", r.State, r.Reason, steps, c.next)
			}
			if got := d.file(t, "x"); got != strings.TrimSpace(c.x) {
				t.Errorf("x is %q", got)
			}
			var tries []int
			for _, one := range d.tries(t) {
				tries = append(tries, one.Try)
			}
			if !slices.Equal(tries, c.tries) {
				t.Errorf("tries %v, want %v", tries, c.tries)
			}
			if c.feed != "" && !strings.Contains(d.feeds[0], c.feed) {
				t.Errorf("the next writer heard %q", d.feeds[0])
			}
		})
	}
}

// step1 is a writer that breaks once.
func step1() step { return step{n: 1, err: errors.New("broke")} }

// newsAfterOne moves the base while the first change is reviewed, so the repair of the CI begins with checks.
func newsAfterOne(d *drains, step string) {
	if step == "review 1" && !d.opened {
		d.news()
	}
}

// A request that an earlier run opened gets a conflict later, and its repair is drained.
func TestADrainedMendGoesOn(t *testing.T) {
	const both = "ours\ntheirs\n"
	d := &drains{plant: clashing(t, &plant{writes: []string{"ours\n", both, "again\n"}, then: func() {}})}
	if r, _ := d.once(t, ""); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	d.push(t, "main", "x", "theirs\n")
	mend := func(at string) (Result, string) {
		t.Helper()
		d.at, d.order, d.steps = at, nil, nil
		if _, err := d.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": "open", "conflict": true}); err != nil {
			t.Fatal(err)
		}
		r := d.router(t)
		if err := r.Mend(t.Context(), func() (func(), bool) { return func() {}, true }); err != nil {
			t.Fatal(err)
		}
		return r.Results()[0], strings.Join(d.steps, ", ")
	}
	r, steps := mend("write 1")
	if d.waits(t, r, 1); steps != "write 1, test 1" {
		t.Error(steps)
	}
	if r, steps = mend(""); r.State != "opened" || steps != "review 1" || d.file(t, "x") != strings.TrimSpace(both) || len(d.tries(t)) != 1 {
		t.Errorf("%s: %s, it did %s", r.State, r.Reason, steps)
	}
}

// counts is a reviewer that finds nothing.
type counts struct{ n *int }

func (c counts) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	*c.n++
	return []contract.Evidence{{Name: "review", Result: "passed"}}, contract.Usage{}, nil
}

func (d *drains) savedStepOf(t *testing.T) (*saved, error) {
	t.Helper()
	return d.router(t).savedStep("T-1")
}
