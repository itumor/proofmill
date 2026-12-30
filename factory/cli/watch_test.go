package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/agent/factoryjob"
	"github.com/itumor/proofmill/internal/waittest"
)

// scene is a factory that keeps running with an orchestrator that the test plays.
type scene struct {
	t          *testing.T
	file, data string
	turns      chan turnOf
	end        func() error
}

type turnOf struct {
	ctx  context.Context
	gate *gate
	over chan int // the exit code of the orchestrator
}

func watched(t *testing.T) *scene {
	t.Helper()
	oldGlance, oldMost := glance, most
	glance, most = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { glance, most = oldGlance, oldMost })
	x := &scene{t: t, file: configured(t, sound), data: t.TempDir(), turns: make(chan turnOf)}
	x.start()
	t.Cleanup(func() { x.end() })
	return x
}

func (x *scene) load() (*config.Config, error) {
	return config.Load(x.file, config.ChangesFile(x.data))
}

func (x *scene) start() {
	x.t.Helper()
	c, err := x.load()
	if err != nil {
		x.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	engine := func(turn context.Context, _ []string, _, _ io.Writer) int {
		one := turnOf{turn, factoryjob.Active.(*gate), make(chan int, 1)}
		select {
		case x.turns <- one:
		case <-ctx.Done():
			return 0
		}
		select {
		case code := <-one.over:
			return code
		case <-turn.Done():
			return 0
		}
	}
	over := make(chan error, 1)
	go func() {
		over <- keep(ctx, c, x.load, x.data, audit.File(x.data), "test", "operator", engine, time.Millisecond)
	}()
	ended := false
	x.end = func() error {
		cancel()
		if ended {
			return nil
		}
		ended = true
		return waittest.Receive(x.t, over, "the end of the factory")
	}
}

func (x *scene) turn(what string) turnOf {
	x.t.Helper()
	return waittest.Receive(x.t, x.turns, what)
}

func (x *scene) log() *audit.Log {
	log, err := audit.Open(audit.File(x.data))
	if err != nil {
		x.t.Fatal(err)
	}
	return log
}

func (x *scene) count(action string) (n int) {
	recs, _ := x.log().Records()
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

func TestAFailedRoundDoesNotEndIt(t *testing.T) {
	x := watched(t)
	x.turn("the first round").over <- 1
	x.turn("a round after a failure").over <- 1
	three := x.turn("a round after two failures")
	if w := control.Watching(x.data); w == nil || w.Failures != 2 || !strings.Contains(w.Problem, "the orchestrator could not start") {
		t.Errorf("%+v", w)
	}
	before, _ := x.log().Checkpoint()
	three.over <- 0
	x.turn("round 4").over <- 0
	x.turn("round 5")
	if w := control.Watching(x.data); w.Failures != 0 || w.Problem != "" {
		t.Errorf("a good round leaves %+v", w)
	}
	if now, _ := x.log().Checkpoint(); now != before {
		t.Errorf("rounds without work wrote %d records", now-before)
	}
	if err := x.end(); err != nil {
		t.Error(err)
	}
	if control.Watching(x.data) != nil {
		t.Error("it still counts as running")
	}
}

func TestThePauseGrows(t *testing.T) {
	for failures, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 16 * time.Minute} {
		if got := pause(time.Minute, failures); got != want {
			t.Errorf("%d failures: %s, want %s", failures, got, want)
		}
	}
	if got := pause(time.Hour, 0); got != time.Hour {
		t.Error("the pause that somebody chose became", got)
	}
}

func TestStopLetsAJobEnd(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	if !one.gate.enter(t.Context()) { // a job starts
		t.Fatal("a job may not start:", one.gate.closed())
	}
	if err := control.Halt(x.log(), x.data, "otto", false); err != nil {
		t.Fatal(err)
	}
	if one.gate.enter(t.Context()) {
		t.Error("a job started after the stop")
	}
	if one.ctx.Err() != nil {
		t.Error("the running job was ended")
	}
	one.gate.leave()
	waittest.Receive(t, one.ctx.Done(), "the end of the round after the last job")
	if err := control.Release(x.log(), x.data, "otto"); err != nil {
		t.Fatal(err)
	}
	if !x.turn("a round after the start").gate.enter(t.Context()) {
		t.Error("no job may start after the start")
	}
}

// Somebody takes the stop back while the last job still works. That round did not fail.
func TestStopAndStartInOneRound(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	one.gate.enter(t.Context())
	if err := control.Halt(x.log(), x.data, "otto", false); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, func() error {
		if one.gate.closed() == nil {
			return errors.New("the round does not know the stop yet")
		}
		return nil
	})
	if err := control.Release(x.log(), x.data, "otto"); err != nil {
		t.Fatal(err)
	}
	one.gate.leave()
	x.turn("the next round")
	if w := control.Watching(x.data); w == nil || w.Failures != 0 || w.Problem != "" {
		t.Errorf("%+v", w)
	}
}

func TestStopNowEndsAJob(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	one.gate.enter(t.Context())
	if err := control.Halt(x.log(), x.data, "otto", true); err != nil {
		t.Fatal(err)
	}
	waittest.Receive(t, one.ctx.Done(), "the end of the running job")
	one.gate.leave()
}

func TestStopSurvivesARestart(t *testing.T) {
	x := watched(t)
	x.turn("a round")
	if err := control.Halt(x.log(), x.data, "otto", false); err != nil {
		t.Fatal(err)
	}
	if err := x.end(); err != nil {
		t.Fatal(err)
	}
	engine := func(context.Context, []string, io.Writer, io.Writer) int { t.Error("a job may have started"); return 0 }
	command := func(args ...string) error {
		return run(context.Background(), append([]string{"--config", x.file, "--data", x.data}, args...), engine)
	}
	for _, args := range [][]string{{"run"}, {"autonomy"}} {
		if err := command(args...); err == nil || !strings.Contains(err.Error(), "stopped by otto") {
			t.Error(args, err)
		}
	}
	if err := command("--role", "viewer", "start"); err == nil || control.Stopped(x.data) == nil {
		t.Error("a viewer started the factory:", err)
	}
	x.start() // it runs again and waits; a round would stand in x.turns
	waittest.Until(t, func() error {
		if control.Watching(x.data) == nil {
			return errors.New("the new process does not run yet")
		}
		return nil
	})
	if err := command("start"); err != nil {
		t.Fatal(err)
	}
	x.turn("a round after the start")
	if n := x.count("factory.started"); n != 1 {
		t.Error(n, "records of the start")
	}
}

func TestStopWorksWithBrokenSettings(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "factory.yaml")
	os.WriteFile(file, []byte("routes: ["), 0o600)
	if err := run(context.Background(), []string{"--config", file, "--data", dir, "stop"}, nil); err != nil || control.Stopped(dir) == nil {
		t.Error("not stopped:", err)
	}
}

func TestBrokenSettingsDuringARun(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	os.WriteFile(x.file, []byte("routes: ["), 0o600)
	if !one.gate.enter(t.Context()) {
		t.Error("a mistake in the file stops the jobs:", one.gate.closed())
	}
	one.gate.leave()
	one.over <- 0
	x.turn("a round with the last good settings").over <- 0
	x.turn("one more").over <- 0
	if n := x.count("config.kept"); n != 1 {
		t.Error(n, "records of one mistake")
	}
	os.WriteFile(x.file, []byte(sound+"limits: { parallel: 2 }\n"), 0o600)
	for range 2 {
		x.turn("a round with the corrected file").over <- 0
	}
	if n := x.count("config.used"); n != 1 {
		t.Error(n, "records of the new settings")
	}
}

func TestASwitchCountsFromTheNextJob(t *testing.T) {
	x := watched(t)
	one := x.turn("a round")
	if !one.gate.enter(t.Context()) {
		t.Fatal(one.gate.closed())
	}
	b, _ := os.ReadFile(x.file)
	text := strings.Replace(string(b), "pack: [go]", "pack: [go]\n    recover: 1", 1)
	if text == string(b) {
		t.Fatal("the sample has another form")
	}
	os.WriteFile(x.file, []byte(text), 0o600)
	if one.gate.enter(t.Context()) {
		t.Error("a job started with the old switches")
	}
	if one.ctx.Err() != nil || !errors.Is(one.gate.closed(), errSwitched) {
		t.Error("the running job does not end cleanly:", one.gate.closed())
	}
	one.gate.leave()
	waittest.Receive(t, one.ctx.Done(), "the end of the old turn")
	if two := x.turn("the next turn"); !two.gate.enter(t.Context()) {
		t.Error("no job starts with the new switches:", two.gate.closed())
	}
}

func TestTheMoneyOfTheDayIsUsedUp(t *testing.T) {
	x := watched(t)
	x.end()
	if _, err := x.log().Append("test", "usage", "T-1", map[string]any{"usage": map[string]any{"usd": 20, "measured": true, "estimated": true}}); err != nil {
		t.Fatal(err)
	}
	c, _ := x.load()
	now, free, err := begin(c, x.load, x.data, audit.File(x.data), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer free()
	started := 0
	engine := func(context.Context, []string, io.Writer, io.Writer) int { started++; return 0 }
	if err := turn(t.Context(), now, x.data, "operator", engine); !errors.Is(err, errSpent) || !strings.Contains(err.Error(), "an estimate") || started != 0 {
		t.Error(started, "routes started:", err)
	}
	os.WriteFile(x.file, []byte(sound+"limits: { usd_per_day: 21 }\n"), 0o600)
	if err := turn(t.Context(), now, x.data, "operator", engine); err != nil || started != 1 {
		t.Error("control:", started, err)
	}
}

func TestOneFactoryForEachFolder(t *testing.T) {
	x := watched(t)
	x.turn("a round")
	c, _ := x.load()
	if err := keep(t.Context(), c, x.load, x.data, audit.File(x.data), "test", "operator", nil, time.Minute); !errors.Is(err, control.ErrKept) {
		t.Error("a second one:", err)
	}
}

func TestRunNeedsARoleThatMayStart(t *testing.T) {
	file := configured(t, sound)
	for role, may := range map[string]bool{"operator": true, "viewer": false, "approver": false} {
		for _, args := range [][]string{{"run"}, {"run", "--watch"}} {
			ctx, cancel := context.WithCancel(t.Context())
			rounds := 0
			engine := func(context.Context, []string, io.Writer, io.Writer) int { rounds++; cancel(); return 0 }
			err := run(ctx, append([]string{"--config", file, "--data", t.TempDir(), "--role", role}, args...), engine)
			cancel()
			if refused := err != nil && strings.Contains(err.Error(), "may not start"); refused == may || (rounds > 0) != may {
				t.Errorf("%s %v: %d rounds, %v", role, args, rounds, err)
			}
		}
	}
}

// Its labels or repos make a project another one. The round under way must not fall back to the defaults.
func TestAChangedProjectKeepsItsLevelInARound(t *testing.T) {
	watching := strings.Replace(sound, "pack: [go]", "pack: [go]\n    autonomy: observe\n    close_ticket: false", 1)
	l, file, _ := under(t, watching)
	os.WriteFile(file, []byte(strings.Replace(watching, "[a/two]", "[a/two, a/three]", 1)), 0o600)
	if c, err := l.load(); err != nil || c.Folder(0) == l.c.Folder(0) {
		t.Fatal("control: the project is the same one:", err)
	}
	if r := l.newest().Routes[0]; r.Level("code", nil) != "observe" || r.Closes() {
		t.Errorf("level %s, closes the ticket %v", r.Level("code", nil), r.Closes())
	}
}

// What needs a person is told after a run, and not again in each round of a factory that keeps running.
func TestARoundWithoutNewsIsQuiet(t *testing.T) {
	x := watched(t)
	x.end()
	if _, err := x.log().Append("test", "job.failed", "T-1", map[string]any{"reason": "the worker ended with exit code 1"}); err != nil {
		t.Fatal(err)
	}
	c, err := x.load()
	if err != nil {
		t.Fatal(err)
	}
	for watch, told := range map[bool]bool{false: true, true: false} {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stderr
		os.Stderr = write
		now := &running{c: c, load: x.load, log: x.log(), who: "test", told: map[string]string{}}
		_, bad := round(t.Context(), now, x.data, "operator", func(context.Context, []string, io.Writer, io.Writer) int { return 0 }, watch)
		os.Stderr = old
		write.Close()
		out, _ := io.ReadAll(read)
		if bad != nil || strings.Contains(string(out), "T-1") != told {
			t.Errorf("watch %v: %v, %s", watch, bad, out)
		}
	}
}

// A conflict that is being solved takes one of the places, and a ticket waits for it.
func TestAPlaceIsForTicketsAndConflicts(t *testing.T) {
	old := glance
	glance = time.Millisecond
	defer func() { glance = old }()
	limit := 1
	g := &gate{may: func() error { return nil }, places: func() int { return limit }}
	if !g.enter(t.Context()) {
		t.Fatal("the first job does not start")
	}
	if in, over := g.try(); in || over {
		t.Errorf("a second job: %v, no job starts any more: %v", in, over)
	}
	in := make(chan bool, 1)
	go func() { in <- g.enter(t.Context()) }()
	g.leave()
	if !waittest.Receive(t, in, "the place of the first job") {
		t.Error("the second job does not start")
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if g.enter(ctx) {
		t.Error("a job starts after the end")
	}
}

// A job that only waits leaves its place to another one, and gets the next free one before any new job.
func TestARestingJobLeavesItsPlace(t *testing.T) {
	old := glance
	glance = time.Millisecond
	defer func() { glance = old }()
	var stop error
	g := &gate{may: func() error { return stop }, places: func() int { return 1 }}
	g.enter(t.Context())
	back := g.rest()
	if g.extra() != 1 {
		t.Error("the orchestrator may not start another job:", g.extra())
	}
	if !g.enter(t.Context()) {
		t.Fatal("nobody gets the place")
	}
	woke := make(chan error, 1)
	go func() { woke <- back(t.Context()) }()
	for waking := 0; waking == 0; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		waking = g.waking
		g.mu.Unlock()
	}
	select {
	case <-woke:
		t.Error("two jobs work in one place")
	case <-time.After(20 * time.Millisecond):
	}
	g.leave()
	if in, _ := g.try(); in {
		t.Error("a new job goes before the one that rested")
	}
	if err := waittest.Receive(t, woke, "the place of the other job"); err != nil || g.extra() != 0 {
		t.Error(err, g.extra())
	}
	back = g.rest()
	stop = errSwitched
	g.try()
	if g.empty() {
		t.Error("the turn ends below a job that rests")
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if back(ended) == nil {
		t.Error("a job goes on after its end")
	}
	if g.leave(); !g.empty() {
		t.Error("a place is lost:", g.working, g.resting)
	}
}
