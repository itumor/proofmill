package checks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// busy is a sandbox that ends each run in a tree with the next exit code of its list, and then with
// the last one. The tree is "base", "new" with all of the change, or "original" without its new tests.
type busy struct {
	ports.Sandbox
	exits  map[string][]int
	passed map[string][]int         // how many tests passed in each run, when the command counts them
	takes  map[string]time.Duration // how long each run in a tree takes

	wrapped bool              // only the command is killed, and not its whole container
	counts  map[string]string // how many tests pass in a tree

	mu     sync.Mutex
	active int
	ran    map[string]int
	limits []contract.Limits
	shared []string // the trees of second runs that were not alone
}

func (b *busy) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	tree := "original"
	if _, err := os.Stat(filepath.Join(r.Source, "done.txt")); err != nil {
		tree = "base"
	} else if _, err := os.Stat(filepath.Join(r.Source, "new_test.sh")); err == nil {
		tree = "new"
	}
	b.mu.Lock()
	if b.ran == nil {
		b.ran = map[string]int{}
	}
	n := b.ran[tree]
	b.ran[tree]++
	b.limits = append(b.limits, r.Limits)
	if n > 0 && b.active > 0 {
		b.shared = append(b.shared, tree)
	}
	b.active++
	b.mu.Unlock()
	time.Sleep(b.takes[tree]) // only in a bubble of synctest
	b.mu.Lock()
	b.active--
	b.mu.Unlock()
	list := b.exits[tree]
	o := ports.Outcome{ExitCode: list[min(n, len(list)-1)], Log: fmt.Sprintf("run %d in %s", n+1, tree)}
	if o.ExitCode == gone { // what the docker command says when a container cannot start
		return ports.Outcome{ExitCode: 1, Log: "Error response from daemon: failed to create task for container"}, nil
	}
	if o.ExitCode != killed || b.wrapped {
		count := b.counts[tree]
		if list := b.passed[tree]; len(list) > 0 {
			count = strconv.Itoa(list[min(n, len(list)-1)])
		}
		o.Log += "\n" + r.Command[6] + " " + count + "\n" // the wrapper came to its end
	}
	return o, nil
}

// gone is the exit code of a run in which the command never began.
const gone = -1

// planned judges a change with one acceptance check, and packed with one test of a pack.
func planned(t *testing.T, b *busy) contract.Evidence {
	t.Helper()
	return line(t, evidence(t, b, nil, contract.Plan{AcceptanceChecks: []contract.Check{{Name: "one", Command: "one"}}}), "plan: one")
}

func packed(t *testing.T, b *busy) []contract.Evidence {
	t.Helper()
	return evidence(t, b, []packs.Pack{{Name: "p", Tests: []packs.Test{{Name: "one", Run: "one"}}}}, contract.Plan{})
}

func evidence(t *testing.T, b *busy, list []packs.Pack, plan contract.Plan) []contract.Evidence {
	t.Helper()
	return judged(t, b, tests{}, list, plan)
}

// judged is evidence with the settings of r.
func judged(t *testing.T, b *busy, r tests, list []packs.Pack, plan contract.Plan) []contract.Evidence {
	t.Helper()
	clone := patched(t, map[string]string{"a.txt": "a\n"}, map[string]string{"done.txt": "done\n", "new_test.sh": "true\n"})
	r.runner = &runner{packs: list, limits: contract.Limits{CPU: 2, MemoryMB: 300, TimeoutS: 60}, base: map[string]outcome{}}
	in := ports.CheckIn{Clone: clone, Image: "i", Sandbox: b, Plan: plan, Apart: len(list) > 0}
	out, _, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range b.limits {
		if l != r.limits {
			t.Errorf("a run had the limits %+v, want %+v", l, r.limits)
		}
	}
	// Only a command that was killed runs alone the second time. The runs that look for a flaky one go in pairs.
	if len(b.shared) > 0 && !r.flaky {
		t.Errorf("second runs beside another one: %q", b.shared)
	}
	return out
}

// wants compares one line of evidence, and how often the command ran in a tree.
func wants(t *testing.T, e contract.Evidence, result, says string, b *busy, tree string, runs int) {
	t.Helper()
	if e.Result != result || !strings.Contains(e.Summary, says) {
		t.Errorf("%+v, want %s with %q", e, result, says)
	}
	if b.ran[tree] != runs {
		t.Errorf("%d runs in %s, want %d", b.ran[tree], tree, runs)
	}
}

const (
	helped = "it needed a second run because memory or time ran out"
	twice  = "memory or time ran out twice"
)

func TestKilledOnceRunsAgain(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {1}, "new": {killed, 0}}}
		e := planned(t, b)
		wants(t, e, "passed", "exit code 0, before the change 1, "+helped, b, "new", 2)
		wants(t, e, "passed", "", b, "base", 1)
		if e.Log != "run 2 in new" {
			t.Errorf("the log is not that of the second run: %q", e.Log)
		}
	})
	t.Run("base", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {killed, 1}, "new": {0}}}
		e := planned(t, b)
		wants(t, e, "passed", "exit code 0, before the change 1; before the change "+helped, b, "base", 2)
		wants(t, e, "passed", "", b, "new", 1)
	})
	t.Run("pack", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": {killed, 0}, "new": {0}}}
		out := packed(t, b)
		wants(t, line(t, out, "p: one"), "passed", helped, b, "original", 2)
		if e := line(t, out, "p: one with the new tests"); e.Summary != "exit code 0" {
			t.Errorf("%+v", e)
		}
	})
	t.Run("new tests", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": {0}, "new": {killed, 0}}}
		wants(t, line(t, packed(t, b), "p: one with the new tests"), "passed", helped, b, "new", 2)
	})
	// Whichever tree is slower, no second run begins before both first runs have ended.
	for _, slow := range []string{"base", "new"} {
		t.Run("alone, slow "+slow, func(t *testing.T) {
			base, now := t.TempDir(), t.TempDir()
			for _, f := range []string{"done.txt", "new_test.sh"} {
				if err := os.WriteFile(filepath.Join(now, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				b := &busy{exits: map[string][]int{"base": {killed, 1}, "new": {killed, 0}}, takes: map[string]time.Duration{"base": time.Minute, "new": time.Minute}}
				b.takes[slow] = time.Hour
				r := &runner{base: map[string]outcome{}}
				was, o, err := r.pair(t.Context(), ports.CheckIn{Image: "i", Sandbox: b}, "key", base, now, shell{run: "one"})
				if err != nil || was.exit != 1 || o.exit != 0 || !was.again || !o.again {
					t.Errorf("%+v %+v %v", was, o, err)
				}
				if len(b.shared) > 0 || b.ran["base"] != 2 || b.ran["new"] != 2 {
					t.Errorf("not alone: %q, runs: %v", b.shared, b.ran)
				}
				if kept, ok := r.base["key"]; !ok || kept.exit != 1 || kept.again {
					t.Errorf("kept for other jobs: %v %+v", ok, kept)
				}
			})
		})
	}
}

func TestKilledTwiceFails(t *testing.T) {
	// A third run would pass.
	list := []int{killed, killed, 0}
	t.Run("plan", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {1}, "new": list}}
		wants(t, planned(t, b), "failed", "exit code 137, before the change 1, "+twice, b, "new", 2)
	})
	t.Run("pack", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": list, "new": {0}}}
		wants(t, line(t, packed(t, b), "p: one"), "failed", "exit code 137, "+twice, b, "original", 2)
	})
	t.Run("new tests", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": {0}, "new": list}}
		wants(t, line(t, packed(t, b), "p: one with the new tests"), "failed", "exit code 137, "+twice, b, "new", 2)
	})
	t.Run("base is not kept", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": list}}
		r := &runner{base: map[string]outcome{}}
		tree := t.TempDir()
		in := ports.CheckIn{Image: "i", Sandbox: b}
		run := func() (outcome, error) { return r.run(t.Context(), in, tree, shell{run: "one"}) }
		o, err := r.before("key", run)
		if err == nil {
			o, err = second(o, func() (outcome, error) { return r.before("key", run) })
		}
		if err != nil || o.exit != killed || b.ran["base"] != 2 || len(r.base) != 0 {
			t.Errorf("%+v %v, runs: %v, kept: %v", o, err, b.ran, r.base)
		}
	})
}

// Docker is away for a moment, so a command never begins. That says nothing about the change: neither that it
// fails, nor that fewer tests passed before it.
func TestACommandThatNeverRanIsNoResult(t *testing.T) {
	suite := []packs.Pack{{Name: "p", Tests: []packs.Test{{Name: "one", Run: "one", Passed: "ok"}}}}
	for name, c := range map[string]struct {
		exits  map[string][]int
		counts map[string]string
		packs  []packs.Pack
		wrong  bool
	}{
		"the change":                    {map[string][]int{"base": {1}, "new": {gone}}, nil, nil, true},
		"before the change":             {map[string][]int{"base": {gone}, "new": {0}}, nil, nil, true},
		"both":                          {map[string][]int{"base": {gone}, "new": {gone}, "original": {gone}}, nil, suite, true},
		"a suite before the change":     {map[string][]int{"base": {gone}, "new": {0}, "original": {0}}, map[string]string{"new": "3", "original": "3"}, suite, true},
		"before the change, killed":     {map[string][]int{"base": {killed}, "new": {0}, "original": {0}}, map[string]string{"new": "3", "original": "3"}, suite, true},
		"control: a command that fails": {map[string][]int{"base": {1}, "new": {1}}, nil, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			b := &busy{exits: c.exits, counts: c.counts}
			clone := patched(t, map[string]string{"a.txt": "a\n"}, map[string]string{"done.txt": "done\n", "new_test.sh": "true\n"})
			r := tests{runner: &runner{packs: c.packs, base: map[string]outcome{}}}
			plan := contract.Plan{AcceptanceChecks: []contract.Check{{Name: "one", Command: "one"}}}
			out, _, err := r.Check(t.Context(), ports.CheckIn{Clone: clone, Image: "i", Sandbox: b, Plan: plan, Apart: len(c.packs) > 0})
			if (err != nil) != c.wrong {
				t.Errorf("%v, %+v", err, out)
			}
			if len(r.base) > 0 && c.wrong && c.exits["base"][0] != 1 {
				t.Errorf("kept for other jobs: %+v", r.base)
			}
		})
	}
}

func TestFailedRunsOnce(t *testing.T) {
	list := []int{1, 0} // a second run would pass
	t.Run("plan", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": list, "new": list}}
		e := planned(t, b)
		wants(t, e, "failed", "exit code 1, before the change 1", b, "new", 1)
		wants(t, e, "failed", "", b, "base", 1)
		if strings.Contains(e.Summary, "ran out") {
			t.Errorf("%+v", e)
		}
	})
	t.Run("pack", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": list, "new": {0}}}
		out := packed(t, b)
		wants(t, line(t, out, "p: one"), "failed", "exit code 1", b, "original", 1)
		if slices.ContainsFunc(out, func(e contract.Evidence) bool { return strings.Contains(e.Summary, "ran out") }) {
			t.Errorf("%+v", out)
		}
	})
	t.Run("new tests", func(t *testing.T) {
		b := &busy{exits: map[string][]int{"base": {0}, "original": {0}, "new": list}}
		wants(t, line(t, packed(t, b), "p: one with the new tests"), "failed", "exit code 1", b, "new", 1)
	})
}

// probed is a sandbox that also tells the two folders apart in which nothing works.
type probed struct {
	ports.Sandbox
	exits map[string][]int // for "base", "new", "nonsense" and "empty"
	ran   map[string]int
	mu    sync.Mutex
}

func (p *probed) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	tree := "empty"
	if b, err := os.ReadFile(filepath.Join(r.Source, "a.txt")); err == nil {
		if tree = "base"; string(b) == nonsense {
			tree = "nonsense"
		}
	}
	if _, err := os.Stat(filepath.Join(r.Source, "done.txt")); err == nil {
		tree = "new"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.ran[tree]
	p.ran[tree]++
	list := p.exits[tree]
	return ports.Outcome{ExitCode: list[min(n, len(list)-1)]}, nil
}

// A run that was killed is no failure, so it does not show that a check can fail.
func TestAKilledRunProvesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		base, nonsense, empty []int
		want, says            string
		probes                int // runs with nonsense
	}{
		"base killed, passes everywhere":   {[]int{killed}, []int{0}, []int{0}, "skipped", "proves nothing: memory or time ran out before it", 1},
		"base killed, fails with nonsense": {[]int{killed}, []int{1}, []int{0}, "passed", "before the change 137", 1},
		"base killed, fails when empty":    {[]int{killed}, []int{0}, []int{1}, "skipped", "says nothing about the change", 1},
		"nonsense killed, passes empty":    {[]int{0}, []int{killed}, []int{0}, "skipped", "proves nothing: it passes before it", 2},
		"nonsense killed once, then fails": {[]int{0}, []int{killed, 1}, []int{0}, "passed", "before the change 0", 2},
	} {
		t.Run(name, func(t *testing.T) {
			p := &probed{ran: map[string]int{}, exits: map[string][]int{"base": c.base, "new": {0}, "nonsense": c.nonsense, "empty": c.empty}}
			clone := patched(t, map[string]string{"a.txt": "a\n"}, map[string]string{"done.txt": "done\n"})
			r := tests{runner: &runner{limits: contract.Limits{CPU: 2, MemoryMB: 300, TimeoutS: 60}, base: map[string]outcome{}}}
			out, _, err := r.Check(t.Context(), ports.CheckIn{Clone: clone, Image: "i", Sandbox: p, Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "one", Command: "one"}}}})
			if err != nil {
				t.Fatal(err)
			}
			if e := line(t, out, "plan: one"); e.Result != c.want || !strings.Contains(e.Summary, c.says) || p.ran["nonsense"] != c.probes {
				t.Errorf("%+v, runs %v; want %s with %q", e, p.ran, c.want, c.says)
			}
		})
	}
}
