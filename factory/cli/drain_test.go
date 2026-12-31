package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/waittest"
)

func init() {
	ports.Register("plan", "deaf", func(ports.Env) (ports.Planner, error) { return theDeaf, nil })
}

// theDeaf is the planner of the test that runs now.
var theDeaf *deaf

// deaf is a planner that does not hear that its context ended.
type deaf struct{ started, free chan struct{} }

func (d *deaf) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	close(d.started)
	<-d.free
	return contract.Plan{}, contract.Usage{}, ports.Final(errors.New("the test wants no plan"))
}

// main runs the command as a person does.
func (d *desk) main(ctx context.Context, args ...string) int {
	return Main(ctx, append([]string{"--config", filepath.Join(d.dir, "factory.yaml"), "--data", d.data}, args...), d.engine)
}

// watch is run --watch. It returns its exit code.
func (d *desk) watch() <-chan int {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	code, gone := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(gone)
		code <- d.main(ctx, "run", "--watch", "--every", tick.String())
	}()
	d.t.Cleanup(func() {
		cancel()
		waittest.Receive(d.t, gone, "the end of the factory")
	})
	return code
}

func (d *desk) has(action string) (n int) {
	d.t.Helper()
	recs, err := audit.Read(audit.File(d.data))
	if err != nil {
		d.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

func TestADrainEndsTheRunWithCodeZero(t *testing.T) {
	d := newDesk(t, works)
	if d.main(t.Context(), "drain") == 0 {
		t.Error("there is no run, and nobody says so")
	}
	if left, _ := os.ReadDir(d.data); len(left) != 0 {
		t.Error("without a run it stored", left)
	}
	d.ticket("tickets", "A")
	code := d.watch()
	d.starts("A", "first")
	if d.main(t.Context(), "--role", "viewer", "drain") == 0 || d.main(t.Context(), "drain", "--within", "0s") == 0 || control.Draining(d.data) != nil {
		t.Error("a viewer drains the run, or somebody without time")
	}
	if got := d.main(t.Context(), "drain"); got != 0 {
		t.Fatal("the drain ended with code", got)
	}
	if o := control.Draining(d.data); o == nil || o.Until.Sub(o.At) != 30*time.Minute {
		t.Errorf("the order is %+v", o)
	}
	d.ticket("tickets", "B")
	d.nothing("after the drain, while A works")
	select {
	case got := <-code:
		t.Fatal("the run ended below the step of A, with code", got)
	default:
	}
	d.free("A")
	if got := waittest.Receive(t, code, "the end of the run after the step of A"); got != 0 {
		t.Error("the run ended with code", got)
	}
	d.nothing("after the end of the run")
	if n := d.has("factory.draining"); n != 1 {
		t.Error(n, "records of the drain")
	}
}

func TestARunAfterADrainNeedsNoStart(t *testing.T) {
	d := newDesk(t, works)
	d.ticket("tickets", "A")
	code := d.watch()
	d.starts("A", "first")
	if got := d.main(t.Context(), "drain"); got != 0 {
		t.Fatal("the drain ended with code", got)
	}
	d.ticket("tickets", "B")
	d.free("A")
	if got := waittest.Receive(t, code, "the end of the run"); got != 0 {
		t.Fatal("the run ended with code", got)
	}
	d.watch()
	for waittest.Receive(t, d.started, "the start of B in the next run") != "B" {
	}
	if control.Stopped(d.data) != nil || control.Draining(d.data) != nil || d.has("factory.started") != 0 {
		t.Error("the next run found an order")
	}
}

// settles returns a wait for the last thing that a round does, for a run that may leave one behind.
func settles(t *testing.T) (wait func()) {
	before := os.Getenv("TMPDIR")
	return func() {
		waittest.Until(t, func() error {
			if os.Getenv("TMPDIR") != before {
				return errors.New("the round that was left behind still works")
			}
			return nil
		})
	}
}

func TestTheTimeLimitEndsAHangingStep(t *testing.T) {
	t.Run("a step that hears it", func(t *testing.T) {
		wait := settles(t)
		d := newDesk(t, works)
		t.Cleanup(wait)
		d.ticket("tickets", "A")
		code := d.watch()
		d.starts("A", "first")
		if got := d.main(t.Context(), "drain", "--within", "200ms"); got != 0 {
			t.Fatal("the drain ended with code", got)
		}
		if got := waittest.Receive(t, code, "the end of the run at the time limit"); got != 0 {
			t.Error("the run ended with code", got)
		}
		wait()
		if d.has("job.waiting") != 1 || d.has("job.failed") != 0 {
			t.Error("the step that was cut off counts as a failure")
		}
	})
	t.Run("a step that does not", func(t *testing.T) {
		theDeaf = &deaf{make(chan struct{}), make(chan struct{})}
		wait := settles(t)
		d := newDesk(t, strings.Replace(works, "provider: desk", "provider: deaf", 1))
		t.Cleanup(func() {
			close(theDeaf.free)
			wait()
		})
		d.ticket("tickets", "A")
		code := d.watch()
		waittest.Receive(t, theDeaf.started, "the start of the step")
		if got := d.main(t.Context(), "drain", "--within", "200ms"); got != 0 {
			t.Fatal("the drain ended with code", got)
		}
		if got := waittest.Receive(t, code, "the end of the run at the time limit"); got != 0 {
			t.Error("the run ended with code", got)
		}
		if control.Watching(d.data) != nil {
			t.Error("the run still holds the data folder")
		}
		if d.has("job.failed") != 0 {
			t.Error("the step that was cut off counts as a failure")
		}
	})
}

// A job that only waits, such as for a CI, does not hold up the end. One that works does.
func TestADrainEndsAWait(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	if !one.gate.enter(t.Context()) || !one.gate.enter(t.Context()) {
		t.Fatal("no job may start:", one.gate.closed())
	}
	one.gate.rest()
	if _, err := control.DrainKeeper(x.log(), x.data, "otto", time.Hour); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, func() error {
		if one.gate.closed() == nil {
			return errors.New("the round does not know the drain yet")
		}
		return nil
	})
	if one.gate.enter(t.Context()) {
		t.Error("a job started after the drain")
	}
	waittest.Never(t, one.ctx.Done(), 30*tick, "the end of the round while a job works")
	one.gate.leave()
	waittest.Receive(t, one.ctx.Done(), "the end of the job that waits")
}

// A stopped factory has a run too, and it ends at once. The stop stays.
func TestADrainOfAStoppedFactory(t *testing.T) {
	x := watched(t)
	x.turn("a round")
	if err := control.Halt(x.log(), x.data, "otto", true); err != nil {
		t.Fatal(err)
	}
	if _, err := control.DrainKeeper(x.log(), x.data, "otto", time.Hour); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, func() error {
		if control.Watching(x.data) != nil {
			return errors.New("it still runs")
		}
		return nil
	})
	if control.Stopped(x.data) == nil {
		t.Error("the drain took the stop back")
	}
}

// A drain that ends the trial of the breaker says nothing about the factory, so the wait does not get longer.
func TestADrainedTrialIsCancelled(t *testing.T) {
	d := &desk{t: t, data: t.TempDir()}
	guard := &control.Guard{Breaker: control.BreakerOf(map[string]any{"failed_jobs": 2.0}), Log: d.log(), Data: d.data, Who: "test"}
	g := &gate{Router: &router.Router{Drain: func() error { return &control.Drain{} }}, may: guard.May, breaker: guard}
	d.fails()
	if guard.May() == nil {
		t.Fatal("control: no pause")
	}
	waited(t, d.data)
	if !g.enterFor(t.Context(), "A") {
		t.Fatal(g.closed())
	}
	if _, err := d.log().Append("test", "job.waiting", "A", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	g.leaveFor(t.Context(), "A")
	if detail := d.logged("breaker.trial.ended", ""); !strings.Contains(detail, `"state":"cancelled"`) || !strings.Contains(detail, `"wait_minutes":15`) {
		t.Error(detail)
	}
}

// A lesson costs money, so none is tested any more once somebody drains the run, and the round does not wait for it.
func TestADrainEndsTheLessons(t *testing.T) {
	quick(t)
	now, _, _ := under(t, learns)
	now.told, now.every = map[string]string{}, time.Hour
	data := t.TempDir()
	k, err := control.Keep(data, "otto")
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	l := learn(t.Context(), now, now.newest(), data, "operator")
	if l == nil {
		t.Fatal("nothing learns although the settings want it")
	}
	defer l.end()
	if !l.may() {
		t.Fatal("control: before the drain it may work")
	}
	if _, err := control.DrainKeeper(now.log, data, "otto", time.Hour); err != nil {
		t.Fatal(err)
	}
	if l.may() {
		t.Error("it goes on after the drain")
	}
}

// A replay that already works ends with the drain, and not only with the last ticket, or its next model is paid
// for a result that nobody gets.
func TestADrainEndsAReplayAtWork(t *testing.T) {
	quick(t)
	s := &spareRoom{}
	g := &gate{may: func() error { return nil }, places: func() int { return 2 }, spare: s}
	s.turn(g, false)
	if !g.enter(t.Context()) {
		t.Fatal("no place for the ticket")
	}
	held, free, ok := s.take(t.Context(), func() bool { return true })
	if !ok {
		t.Fatal("no place for the replay")
	}
	defer free()
	if held.Err() != nil {
		t.Fatal("control: before the drain it works")
	}
	g.drain(&control.Drain{By: "otto"})
	if held.Err() == nil {
		t.Error("the replay goes on after the drain")
	}
	if g.enter(t.Context()) {
		t.Error("a new job starts after the drain")
	}
}
