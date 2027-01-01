package router

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// teller is a gate that says whether a person has to merge, as the built-in one does for the level of the request.
type teller struct {
	yes
	asked int
}

func (g *teller) Opened(_ context.Context, o ports.Opened) (ports.Decision, error) {
	g.asked++
	return ports.Decision{Reason: "level " + o.Level, Person: o.Level != "auto" && o.Level != "auto_now"}, nil
}

// attended is a plant whose finished request gets conflicts.
type attended struct {
	*plant
	gate  *teller
	waits bool // wait_with_conflicts
	level string
	drain error
}

// finishes opens the request of a job whose change has this class.
func finishes(t *testing.T, waits bool, class, level string, recover int) *attended {
	t.Helper()
	l := &attended{plant: &plant{writes: []string{"ours\n"}, class: class, then: func() {}}, gate: &teller{}, waits: waits, level: level}
	l.cfg = &config.Config{Limits: config.Limits{"repair_rounds": float64(recover)}}
	l.gates = l.gate
	clashing(t, l.plant)
	r := l.router(t)
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if got := r.Results()[0]; got.State != "opened" || len(l.fed) != 1 || l.gate.asked != 1 {
		t.Fatalf("control: %+v, %d runs of the writer", got, len(l.fed))
	}
	return l
}

func (l *attended) router(t *testing.T) *Router {
	t.Helper()
	r := l.plant.router(t)
	r.route.WaitWithConflicts, r.route.Autonomy = l.waits, l.level
	r.Drain = func() error { return l.drain }
	return r
}

// look is what a round does with open requests.
func (l *attended) look(t *testing.T) []Result {
	t.Helper()
	s, _ := l.State(t.Context(), "", "")
	if _, err := l.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": s.State, "conflict": s.Conflict}); err != nil {
		t.Fatal(err)
	}
	r := l.router(t)
	if err := r.Mend(t.Context(), func() (func(), bool) { return func() {}, true }); err != nil {
		t.Fatal(err)
	}
	return r.Results()
}

// start is what the button and the command do.
func (l *attended) start(t *testing.T) int {
	t.Helper()
	c := &config.Config{Routes: []config.Route{{ResolveConflicts: true, WaitWithConflicts: l.waits}}}
	c.Routes[0].To.Repos = []string{"a/app"}
	n, err := StartAgain(l.log, c, "ann", "T-1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (l *attended) seen(t *testing.T) string {
	t.Helper()
	list, _ := l.conflicts(t)
	return strings.Join(list, " ")
}

const sides = "ours\ntheirs\n"

func TestAWaitingRequestKeepsItsTries(t *testing.T) {
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprint(waits), func(t *testing.T) {
			t.Parallel()
			l := finishes(t, waits, "factory_policy", "propose", 2)
			head := l.head()
			var last Result
			for i := range 3 {
				theirs := fmt.Sprintf("theirs %d\n", i)
				l.push(t, "main", "x", theirs)
				l.writes = []string{"ours\n" + theirs}
				for range 2 { // the second look finds nothing new
					if got := l.look(t); len(got) > 0 {
						last = got[0]
					}
				}
			}
			if waits {
				list, c := l.conflicts(t)
				if len(l.fed) != 1 || len(l.tries(t)) != 0 || strings.Join(list, " ") != "waits waits waits" || l.head() != head {
					t.Errorf("%d runs of the writer, %+v, %q", len(l.fed), l.tries(t), list)
				}
				if c.Head != head || c.Base != l.git(t, l.repo, "rev-parse", "main") || !slices.Equal(c.Files, []string{"x"}) || c.URL != "plant:1" {
					t.Errorf("the note says %+v", c)
				}
				if last.State != "opened" || !strings.Contains(last.Reason, "waits for the person who has to merge it, and will be solved when they decide. In conflict: x") {
					t.Errorf("%+v", last)
				}
				return
			}
			if len(l.fed) != 3 || len(l.tries(t)) != 2 || l.seen(t) != "found solved found solved found kept" || !strings.Contains(last.Reason, "no try is left, 2 of 2 are used") {
				t.Errorf("without the setting: %d runs of the writer, %+v, %q, %+v", len(l.fed), l.tries(t), l.seen(t), last)
			}
		})
	}
}

func TestAPersonStartsAConflictWithoutATry(t *testing.T) {
	conflict := func(t *testing.T, recover int) *attended {
		t.Helper()
		l := finishes(t, true, "factory_policy", "propose", recover)
		l.push(t, "main", "x", "theirs\n")
		l.writes = []string{sides}
		l.look(t)
		if l.seen(t) != "waits" {
			t.Fatalf("control: %q", l.seen(t))
		}
		return l
	}
	t.Run("no try is left", func(t *testing.T) {
		t.Parallel()
		l := conflict(t, 0)
		checks, gate, looks := l.check.calls, l.gate.asked, len(l.heads)
		if n := l.start(t); n != 1 {
			t.Fatalf("%d conflicts wait", n)
		}
		got := l.look(t)
		list, c := l.conflicts(t)
		if len(got) != 1 || got[0].State != "opened" || got[0].Reason != "" || strings.Join(list, " ") != "waits asked found solved" || !c.Extra || l.file(t, "x") != strings.TrimSpace(sides) || len(l.fed) != 2 || len(l.tries(t)) != 0 {
			t.Errorf("%+v, %q, %+v, %d runs of the writer", got, list, c, len(l.fed))
		}
		if l.check.calls != checks+1 || l.gate.asked != gate+1 || len(l.heads) != looks+1 {
			t.Errorf("%d checks, %d answers of the gate, %d commits with a CI", l.check.calls-checks, l.gate.asked-gate, len(l.heads)-looks)
		}
		recs, _ := l.log.Records()
		ci, asks := false, false
		for _, r := range recs {
			if r.Action == "conflict.solved" {
				ci, asks = false, false
			}
			ci = ci || r.Action == "ci" && strings.Contains(string(r.Detail), `"passed"`)
			asks = asks || r.Action == "gate.merge" && strings.Contains(string(r.Detail), `"allow":false`)
			if r.Action == "conflict.asked" && r.Actor != "ann" {
				t.Errorf("%s decided", r.Actor)
			}
		}
		if !ci || !asks {
			t.Errorf("after the solved conflict: CI %v, the gate asks for a person %v", ci, asks)
		}
		l.push(t, "main", "x", "changed\n") // the next one waits again, and needs a decision of its own
		l.look(t)
		if l.seen(t) != "waits asked found solved waits" || len(l.fed) != 2 {
			t.Errorf("%q, %d runs of the writer", l.seen(t), len(l.fed))
		}
		l.writes = []string{"ours\nchanged\n"}
		if l.start(t); len(l.look(t)) != 1 || l.file(t, "x") != "ours\nchanged" {
			t.Errorf("the second decision: %q", l.seen(t))
		}
	})
	t.Run("a try is left", func(t *testing.T) {
		t.Parallel()
		l := conflict(t, 2)
		l.start(t)
		l.look(t)
		if _, c := l.conflicts(t); len(l.tries(t)) != 1 || c.Extra || c.Try != 1 || l.seen(t) != "waits asked found solved" {
			t.Errorf("%+v, %+v", l.tries(t), c)
		}
	})
	t.Run("the base moves on while the CI runs", func(t *testing.T) {
		t.Parallel()
		l := conflict(t, 0)
		solved := false
		l.clash = func() bool {
			if !solved && l.seen(t) == "waits asked found solved" {
				solved = true
				l.push(t, "main", "x", "more\n")
			}
			return l.merges()
		}
		l.start(t)
		if got := l.look(t); len(got) != 1 || got[0].State != "opened" || l.seen(t) != "waits asked found solved waits" || len(l.fed) != 2 {
			t.Errorf("%+v, %q", got, l.seen(t))
		}
	})
	t.Run("the attempt fails", func(t *testing.T) {
		t.Parallel()
		l := conflict(t, 0)
		l.build = step{n: 1000, err: errors.New("breaks")}
		l.start(t)
		for range 3 { // a restart gives no second attempt
			l.look(t)
		}
		if runs := len(l.fed); runs != 2 || !strings.HasSuffix(l.seen(t), " kept") || l.start(t) != 0 {
			t.Errorf("%d runs of the writer, %q", runs, l.seen(t))
		}
	})
	t.Run("a drain before the attempt", func(t *testing.T) {
		t.Parallel()
		l := conflict(t, 0)
		l.start(t)
		l.drain = errors.New("the run ends soon")
		l.look(t)
		l.drain = nil
		if got := l.look(t); len(got) != 1 || got[0].State != "opened" || l.file(t, "x") != strings.TrimSpace(sides) || len(l.fed) != 2 {
			t.Errorf("%+v, %q, %d runs of the writer", got, l.seen(t), len(l.fed))
		}
	})
	t.Run("a drain takes the attempt back", func(t *testing.T) {
		t.Parallel()
		b := &box{Units: []boxUnit{{Waits: &waiting{Extra: true, fresh: true}}}}
		j := &job{granted: b.Units[0].Waits, tries: -1} // what saveWork makes of no try
		if j.regain(); j.tries != 0 || b.Units[0].Waits.Extra {
			t.Errorf("%d tries, %+v", j.tries, b.Units[0].Waits)
		}
	})
}

func TestASecondStartWithoutAConflict(t *testing.T) {
	t.Parallel()
	l := finishes(t, true, "factory_policy", "propose", 0)
	if n := l.start(t); n != 0 {
		t.Errorf("%d conflicts before there is one", n)
	}
	l.push(t, "main", "x", "theirs\n")
	l.writes = []string{sides}
	l.look(t)
	if l.start(t) != 1 || l.start(t) != 0 { // two clicks are one decision
		t.Errorf("%q", l.seen(t))
	}
	l.look(t)
	head, seen, runs := l.head(), l.seen(t), len(l.fed)
	if seen != "waits asked found solved" {
		t.Fatalf("control: %q", seen)
	}
	if n, got := l.start(t), l.look(t); n != 0 || len(got) != 0 || l.head() != head || l.seen(t) != seen || len(l.fed) != runs {
		t.Errorf("%d conflicts, %+v, %q, %d runs of the writer", n, got, l.seen(t), len(l.fed)-runs)
	}
}

func TestAMergeOfTheFactorySolvesItsConflicts(t *testing.T) {
	for _, waits := range []bool{true, false} {
		t.Run(fmt.Sprint(waits), func(t *testing.T) {
			t.Parallel()
			l := finishes(t, waits, "code", "auto_now", 2)
			l.push(t, "main", "x", "theirs\n")
			l.writes = []string{sides}
			got := l.look(t)
			if len(got) != 1 || got[0].Reason != "" || l.seen(t) != "found solved" || len(l.tries(t)) != 1 || len(l.fed) != 2 || l.file(t, "x") != strings.TrimSpace(sides) {
				t.Errorf("%+v, %q, %+v", got, l.seen(t), l.tries(t))
			}
		})
	}
}
