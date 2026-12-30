package control

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// watchman is a guard whose clock the test moves.
type watchman struct {
	*Guard
	t     *testing.T
	ahead time.Duration
}

func guarded(t *testing.T) *watchman {
	t.Helper()
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	w := &watchman{t: t}
	begin := time.Now()
	w.Guard = &Guard{Breaker: BreakerOf(map[string]any{"failed_jobs": 2.0, "window_minutes": 6000.0}), Log: log, Data: data, Who: "test",
		Now: func() time.Time { return begin.Add(w.ahead) }}
	return w
}

func (w *watchman) logs(action, job string) {
	w.t.Helper()
	if _, err := w.Log.Append("test", action, job, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *watchman) count(action string) (n int) {
	w.t.Helper()
	recs, err := w.Log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

// paused makes two jobs fail and returns the pause that follows.
func (w *watchman) paused() *Pause {
	w.t.Helper()
	w.logs("job.failed", "T-1")
	if err := w.May(); err != nil {
		w.t.Fatal("one failed job of two:", err)
	}
	w.logs("job.failed", "T-2")
	return w.waits()
}

// waits expects that no job may start, and returns the pause.
func (w *watchman) waits() *Pause {
	w.t.Helper()
	p := (*Pause)(nil)
	if err := w.May(); !errors.As(err, &p) {
		w.t.Fatalf("a job may start: %v", err)
	}
	if trial, err := w.Enter(); trial != nil || !errors.As(err, &p) {
		w.t.Fatalf("a job starts: %v, %v", trial, err)
	}
	return p
}

// tries runs a trial that ends with state.
func (w *watchman) tries(state string) {
	w.t.Helper()
	for range 2 { // to ask does not use it up
		if err := w.May(); err != nil {
			w.t.Fatal("no trial after the wait:", err)
		}
	}
	trial, err := w.Enter()
	if err != nil || trial == nil {
		w.t.Fatalf("%v, %v", trial, err)
	}
	if p := w.waits(); p.Trial == 0 {
		w.t.Error("the pause does not know of its trial:", p)
	}
	w.logs("job.failed", "OLD-1") // a job from before the pause
	if state != "" {
		w.logs("job."+state, "T-3")
	}
	key, got, err := trial.State(func(key string) bool { return key == "T-3" })
	if err != nil || got != state || state != "" && key != "T-3" {
		w.t.Fatalf("the trial ended as %q %q, %v", key, got, err)
	}
	if err := trial.End(key, got); err != nil {
		w.t.Fatal(err)
	}
}

func TestBreakerPausesAtAThreshold(t *testing.T) {
	w := guarded(t)
	p := w.paused()
	if p.Wait != 15*time.Minute || !strings.Contains(p.Error(), "failed_jobs 2 of 2") {
		t.Errorf("%+v", p)
	}
	w.ahead = 15*time.Minute - time.Second
	w.waits()
	if n := w.count("breaker.paused"); n != 1 {
		t.Errorf("%d records of one pause", n)
	}
	if Stopped(w.Data) != nil {
		t.Error("the breaker gave the order of a person")
	}
	// Another process finds the same pause, also when its text is broken.
	next := &Guard{Breaker: w.Breaker, Log: w.Log, Data: w.Data, Now: w.Now}
	if next.May() == nil {
		t.Error("a restart ends the pause")
	}
	if err := os.WriteFile(pauseFile(w.Data), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.waits(); w.count("breaker.paused") != 2 {
		t.Error("the log does not say that the wait began again")
	}
	w.ahead += 15 * time.Minute
	w.tries("opened")
}

func TestTrialWithARequestEndsThePause(t *testing.T) {
	for _, state := range []string{"opened", "exists"} {
		w := guarded(t)
		w.paused()
		w.ahead = 15 * time.Minute
		w.tries(state)
		if p, err := Paused(w.Data); p != nil || err != nil {
			t.Fatalf("%s: %v, %v", state, p, err)
		}
		for range 2 {
			if trial, err := w.Enter(); trial != nil || err != nil {
				t.Errorf("%s: the older failures still count: %v, %v", state, trial, err)
			}
		}
		if w.count("breaker.trial") != 1 || w.count("breaker.ended") != 1 {
			t.Errorf("%s: the trial or its end is not in the log", state)
		}
		w.logs("job.failed", "T-5")
		w.logs("job.failed", "T-6")
		if p := w.waits(); p.Wait != 15*time.Minute {
			t.Errorf("%s: a new pause begins with %s", state, p.Wait)
		}
	}
}

func TestFailedTrialDoublesTheWait(t *testing.T) {
	w := guarded(t)
	w.paused()
	w.ahead = 15 * time.Minute
	for i, minutes := range []int{30, 60, 120, 240, 360, 360} {
		w.tries("failed")
		want := time.Duration(minutes) * time.Minute
		w.ahead += want - time.Second
		if p := w.waits(); p.Wait != want {
			t.Fatalf("after %d failed trials the wait is %s, want %s", i+1, p.Wait, want)
		}
		w.ahead += time.Second
	}
	if n := w.count("breaker.trial.ended"); n != 6 {
		t.Errorf("%d ends of 6 trials in the log", n)
	}
}

func TestAnyOtherEndRepeatsTheWait(t *testing.T) {
	w := guarded(t)
	w.paused()
	w.ahead = 15 * time.Minute
	w.tries("failed")
	for _, state := range []string{"waiting", "refused", "cancelled"} {
		w.ahead += 30 * time.Minute
		if w.tries(state); w.waits().Wait != 30*time.Minute {
			t.Errorf("%s changes the wait", state)
		}
	}
	// A killed process leaves its trial behind, and its late end changes nothing.
	w.ahead += 30 * time.Minute
	trial, err := w.Enter()
	if err != nil || trial == nil {
		t.Fatal(trial, err)
	}
	if err := w.Recover(); err != nil {
		t.Fatal(err)
	}
	if p := w.waits(); p.Trial != 0 || p.Wait != 30*time.Minute {
		t.Errorf("after a crash: %+v", p)
	}
	if err := trial.End("T-3", "opened"); err != nil {
		t.Fatal(err)
	}
	w.waits()
	// Where nothing ran, the next job is the same trial.
	w.ahead += 30 * time.Minute
	before := w.count("breaker.trial")
	w.tries("")
	w.tries("")
	w.tries("opened")
	if n := w.count("breaker.trial") - before; n != 1 {
		t.Errorf("%d records of one trial", n)
	}
}

func TestStopByAPersonStaysAfterTheWait(t *testing.T) {
	w := guarded(t)
	w.paused()
	if err := Halt(w.Log, w.Data, "otto", false); err != nil {
		t.Fatal(err)
	}
	for _, w.ahead = range []time.Duration{15 * time.Minute, 24 * time.Hour} {
		o := (*Order)(nil)
		if err := w.May(); !errors.As(err, &o) || o.By != "otto" {
			t.Errorf("after %s: %v", w.ahead, err)
		}
		if trial, err := w.Enter(); trial != nil || !errors.As(err, &o) {
			t.Errorf("after %s a trial starts: %v, %v", w.ahead, trial, err)
		}
	}
	if Stopped(w.Data) == nil || w.count("breaker.trial") != 0 {
		t.Error("the stop is gone")
	}
	if err := Release(w.Log, w.Data, "otto"); err != nil {
		t.Fatal(err)
	}
	w.tries("opened") // the pause was only covered

	// A trial that ends well during a stop takes back the pause and not the stop.
	w.logs("job.failed", "T-5")
	w.logs("job.failed", "T-6")
	w.waits()
	w.ahead += 15 * time.Minute
	trial, err := w.Enter()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(Halt(w.Log, w.Data, "otto", false), trial.End("T-7", "opened")); err != nil {
		t.Fatal(err)
	}
	if p, _ := Paused(w.Data); p != nil || Stopped(w.Data) == nil {
		t.Error(fmt.Sprint("pause ", p, ", stop ", Stopped(w.Data)))
	}
}
