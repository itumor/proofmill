package router

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// round is one router that is asked again and again, as in a round of run --watch.
type round struct {
	t *testing.T
	*Router
	size func() int // of the log
	on   int        // how often GoesOn was called
}

func newRound(t *testing.T, r *Router, size func() int) *round {
	x := &round{t: t, Router: r, size: size}
	r.GoesOn = func() { x.on++ }
	return x
}

// ask looks at a ticket and returns its only result. The tracker of a plant calls the ticket T-1 only "1".
func (x *round) ask(key string) Result {
	x.t.Helper()
	x.Do(x.t.Context(), domain.Issue{Identifier: key})
	var mine []Result
	name := "T-" + strings.TrimPrefix(key, "T-")
	for _, res := range x.Results() {
		if res.Ticket == name {
			mine = append(mine, res)
		}
	}
	if len(mine) != 1 {
		x.t.Fatalf("%s counts %d times: %+v", key, len(mine), mine)
	}
	if b, err := json.Marshal(mine[0]); err != nil || strings.Contains(strings.ToLower(string(b)), "again") {
		x.t.Errorf("the log and the output get the mark: %s %v", b, err)
	}
	if x.Waits(key) != mine[0].Again {
		x.t.Errorf("Waits says %v for %+v", x.Waits(key), mine[0])
	}
	return mine[0]
}

// waits asks a few times. Only the first answer may write something down.
func (x *round) waits(key, why string) {
	x.t.Helper()
	size := 0
	for i := range 4 {
		if res := x.ask(key); res.State != "waiting" || !res.Again || !strings.Contains(res.Reason, why) {
			x.t.Fatalf("question %d: %+v, want a wait for %q", i+1, res, why)
		}
		if now := x.size(); i > 0 && now != size {
			x.t.Errorf("question %d wrote %d records", i+1, now-size)
		} else {
			size = now
		}
	}
	if x.on != 0 {
		x.t.Error("a ticket that waits on counts as one that works")
	}
}

func (c *crew) router() *Router {
	c.t.Helper()
	book, err := ledger.Open(filepath.Join(c.dir, "route"))
	if err != nil {
		c.t.Fatal(err)
	}
	r := &Router{cfg: c.cfg, log: c.log, actor: "test", Intake: c, planner: c, gates: yes{}, forge: c, ledger: book, models: c,
		writer: hand{crew: c}, checks: []ports.Check{c}, data: c.dir, Trace: c.dir}
	r.route.To.Repos, r.route.Orchestrate = []string{"a/app"}, !c.off
	return r
}

func (l *line) router() *Router {
	l.t.Helper()
	book, err := ledger.Open(filepath.Join(l.dir, "route"))
	if err != nil {
		l.t.Fatal(err)
	}
	r := &Router{cfg: l.cfg, log: l.log(), actor: "test", Intake: l.intake, planner: l.planner, gates: l.gate, forge: l.queue, ledger: book}
	r.route.To.Repos = []string{"a/app"}
	return r
}

func (l *line) size() int {
	recs, err := l.log().Records()
	if err != nil {
		l.t.Fatal(err)
	}
	return len(recs)
}

func TestAskingAgainCostsNothing(t *testing.T) {
	t.Run("after", func(t *testing.T) {
		l := newLine(t, map[string]string{"T-1": "", "T-2": "after:t-1"})
		x := newRound(t, l.router(), l.size)
		x.waits("T-2", "waits for T-1")
		l.plans(0)
		l.state["proofmill/T-1"] = "merged"
		if res := x.ask("T-2"); res.State+" "+res.Reason != started || res.Again || x.on != 1 {
			t.Errorf("after the merge: %+v, it went on %d times", res, x.on)
		}
		l.plans(1)
	})

	t.Run("orchestrate", func(t *testing.T) {
		c := newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go"})
		x := newRound(t, c.router(), c.size)
		if res := x.ask("T-1"); res.State != "opened" || res.Again {
			t.Fatalf("%+v", res)
		}
		x.waits("T-2", "waits for T-1: both change x.go (orchestrate)")
		c.planned("T-2", 1)
		c.ends("T-1", "merged")
		if res := x.ask("T-2"); res.State != "opened" || res.Again || x.on != 1 {
			t.Errorf("after the merge: %+v, it went on %d times", res, x.on)
		}
		if n := strings.Count(strings.Join(c.actions("T-2"), " "), "recover"); n != 0 {
			t.Errorf("the questions took %d tries", n)
		}
	})

	t.Run("hold_overlap", func(t *testing.T) {
		o := newOverlapped(t, ledger.Request{Ticket: "T-7", URL: "https://forge.example/7", Files: []string{"x"}}, "x")
		r := o.router(t)
		r.forge, r.planner, r.route.HoldOverlap = o.forge, broad{Planner: o.plant, files: o.files}, true
		x := newRound(t, r, func() int {
			recs, err := o.log.Records()
			if err != nil {
				t.Fatal(err)
			}
			return len(recs)
		})
		x.waits("1", "https://forge.example/7")
		if o.plan.calls != 1 || len(o.fed) != 0 {
			t.Errorf("%d plans and %d runs of the writer, want 1 and none", o.plan.calls, len(o.fed))
		}
		o.forge.other = "merged"
		if res := x.ask("1"); res.State != "opened" || res.Again || x.on != 1 || o.plan.calls != 1 {
			t.Errorf("after the merge: %+v, it went on %d times, %d plans", res, x.on, o.plan.calls)
		}
	})
}

func TestOnlyAWaitForATicketIsAskedAgain(t *testing.T) {
	t.Run("labels", func(t *testing.T) {
		l := newLine(t, map[string]string{"T-1": "", "T-2": "after:t-1", "T-3": "after:t-3", "T-4": "after:t-1"})
		x := newRound(t, l.router(), l.size)
		for key, want := range map[string]string{"T-1": started, "T-3": "refused refused: T-3 has the label after:t-3, so it would wait for itself"} {
			if res := x.ask(key); res.Again || res.State+" "+res.Reason != want {
				t.Errorf("%+v, want %q", res, want)
			}
		}
		if !x.ask("T-2").Again || !x.ask("T-4").Again {
			t.Error("control: a wait for a ticket is not marked")
		}
		l.tickets["T-2"].Labels = nil // now it waits for the approval of a person, and its last answer counts
		if res := x.ask("T-2"); res.Again || res.State+" "+res.Reason != started {
			t.Errorf("a wait for a person: %+v", res)
		}
		l.asked, l.down, l.cfg.Limits = 0, 9, map[string]float64{"repair_rounds": 0}
		if res := x.ask("T-4"); res.Again || res.State != "failed" {
			t.Errorf("a failure: %+v", res)
		}
	})

	t.Run("open_requests", func(t *testing.T) {
		l := newLine(t, map[string]string{"T-1": ""})
		l.cfg.Features["request"], l.cfg.Limits = config.Feature{On: true}, map[string]float64{"open_requests": 0}
		if res := newRound(t, l.router(), l.size).ask("T-1"); res.Again || res.State != "waiting" {
			t.Errorf("a wait for the merge of any request: %+v", res)
		}
	})

	t.Run("orchestrate", func(t *testing.T) {
		c := newCrew(t, map[string]string{"T-1": "x.go", "T-2": "y.go", "T-3": "z.go"})
		c.labels["T-2"], c.labels["T-3"], c.broken["T-1"] = "after:T-1", "after:T-9", true
		x := newRound(t, c.router(), c.size)
		if res := x.ask("T-1"); res.Again || res.State != "failed" {
			t.Errorf("a failure: %+v", res)
		}
		for _, key := range []string{"T-2", "T-3"} { // the one that failed, and one that nobody knows
			if res := x.ask(key); res.Again || res.State != "waiting" || !strings.HasSuffix(res.Reason, byPerson) {
				t.Errorf("only a person can end it: %+v", res)
			}
		}
	})
}
