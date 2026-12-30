package cli

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/waittest"
)

func quick(t *testing.T) {
	t.Helper()
	old := glance
	glance = time.Millisecond
	t.Cleanup(func() { glance = old })
}

// A replay takes only a place that is free, and a ticket that wants the place gets it.
func TestLearnGivesItsPlaceBack(t *testing.T) {
	quick(t)
	room := &spareRoom{}
	limit := 2
	g := &gate{may: func() error { return nil }, places: func() int { return limit }, spare: room}
	if _, _, ok := room.try(t.Context()); ok {
		t.Fatal("a replay starts before any project had its turn")
	}
	room.turn(g, false)
	if _, _, ok := room.try(t.Context()); ok {
		t.Fatal("a replay starts before the orchestrator looked for tickets")
	}
	yes := func() bool { return true }
	held, free, ok := room.take(t.Context(), yes)
	if !ok {
		t.Fatal("a replay gets no free place")
	}
	if _, _, ok := room.try(t.Context()); ok {
		t.Error("two replays work at the same time")
	}
	if !g.enter(t.Context()) || held.Err() != nil {
		t.Fatal("control: with two places, the first ticket and the replay both work")
	}
	in := make(chan bool, 1)
	go func() { in <- g.enter(t.Context()) }()
	waittest.Receive(t, held.Done(), "the end of the replay")
	select {
	case <-in:
		t.Error("the ticket starts before the replay has left its place")
	default:
	}
	free()
	if !waittest.Receive(t, in, "the place of the replay") {
		t.Error("the ticket does not start")
	}
	if _, _, ok := room.try(t.Context()); ok {
		t.Error("a replay starts although all places are taken")
	}

	// A job that rested goes before a replay too.
	back := g.rest()
	if held, free, ok = room.take(t.Context(), yes); !ok {
		t.Fatal("the place of a job that rests is free")
	}
	woke := make(chan error, 1)
	go func() { woke <- back(t.Context()) }()
	waittest.Receive(t, held.Done(), "the end of the second replay")
	free()
	if err := waittest.Receive(t, woke, "the place of the second replay"); err != nil {
		t.Error(err)
	}
	g.leave()
	g.shut(&control.Order{})
	if _, _, ok := room.try(t.Context()); ok {
		t.Error("a replay starts after a stop")
	}
	if _, _, ok := room.take(t.Context(), func() bool { return false }); ok {
		t.Error("a replay starts although it may not")
	}
}

const learns = sound + "  memory: { on: true, repo: a/lessons, learn: true }\n"

// While a lesson is tested and no ticket waits, the round stays open and looks for tickets.
func TestARoundStaysOpenForALesson(t *testing.T) {
	quick(t)
	now, file, _ := under(t, learns)
	now.told, now.every = map[string]string{}, 5*time.Millisecond
	data := t.TempDir()
	begin := func() *lessons {
		ctx, stop := context.WithCancel(t.Context())
		l := &lessons{spare: &spareRoom{}, stop: stop, done: make(chan struct{}), now: now, may: func() bool { return control.Stopped(data) == nil }}
		go func() {
			defer close(l.done)
			if held, free, ok := l.spare.take(ctx, l.may); ok {
				<-held.Done()
				free()
			}
		}()
		return l
	}
	l := begin()
	if !l.wait(t.Context()) || !l.wait(t.Context()) {
		t.Error("the round ends during a replay")
	}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := control.Halt(log, data, "otto", false); err != nil {
		t.Fatal(err)
	}
	if l.wait(t.Context()) {
		t.Error("the round stays open after a stop")
	}
	l.end()
	if l.wait(t.Context()) {
		t.Error("the round stays open without a lesson")
	}

	// The real one: without a job to learn from it ends by itself, and a changed file ends its work.
	c := now.newest()
	if l := learn(t.Context(), now, c, t.TempDir(), "operator"); l == nil {
		t.Error("nothing learns although the settings want it")
	} else {
		if !l.may() {
			t.Error("control: with the same file it may work")
		}
		if err := os.WriteFile(file, []byte(strings.Replace(learns, "learn: true", "learn: false", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if l.may() {
			t.Error("it goes on after learn was switched off")
		}
		waittest.Receive(t, l.done, "the end without a job")
		if l.end(); l.err != nil {
			t.Error(l.err)
		}
	}
	c, err = now.load()
	if err != nil {
		t.Fatal(err)
	}
	if learn(t.Context(), now, c, t.TempDir(), "operator") != nil {
		t.Error("it learns while it is off")
	}
	var none *lessons
	if none.end(); none.wait(t.Context()) || none.place() != nil {
		t.Error("without learning, something changes")
	}
}

// run --watch learns from a stopped job beside the tickets. A forge that is away breaks the lesson off, never
// the round, and a later round tries again until the job is given up.
func TestABrokenLessonDoesNotFailTheRound(t *testing.T) {
	x := watched(t)
	log := x.log()
	for _, r := range []struct {
		action string
		detail any
	}{
		{"gate.start", map[string]any{"allow": true}},
		{"plan", map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "a/two", "files": []string{"x"}}},
			"acceptance_checks": []any{map[string]any{"name": "t", "command": "sh t"}}}, "ticket": map[string]any{"key": "J-1", "title": "t"}}},
		{"job.refused", map[string]any{"result": map[string]any{"reason": "refused: check \"Go: test\" failed with exit code 1"}}},
	} {
		if _, err := log.Append("a", r.action, "J-1", r.detail); err != nil {
			t.Fatal(err)
		}
	}
	x.turn("a round without the setting").over <- 0
	x.turn("one more").over <- 0
	if n := x.count("lesson.delayed") + x.count("gate.follow_up"); n != 0 {
		t.Error("control: it learns while it is off:", n)
	}
	if err := os.WriteFile(x.file, []byte(learns), 0o600); err != nil {
		t.Fatal(err)
	}
	for x.count("lesson.unjudged") == 0 { // the third failure
		x.turn("a round that learns").over <- 0
	}
	if n := x.count("lesson.delayed"); n != 2 {
		t.Error(n, "failures before the job was given up, want 2")
	}
	if w := control.Watching(x.data); w == nil || w.Failures != 0 {
		t.Errorf("the rounds fail: %+v", w)
	}
	x.turn("a round after it")
}
