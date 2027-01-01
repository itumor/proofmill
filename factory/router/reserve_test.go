package router

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
	"github.com/itumor/proofmill/internal/domain"
)

// sharing is one of two factories with a data folder each. They have one forge and one repo.
type sharing struct {
	*plant
	store *reserve.Store
	now   time.Time
	hub   *hub
}

// hub is the forge that two factories share.
type hub struct {
	requests []string // the branches with an open request
	opened   int
}

func (s *sharing) Find(context.Context, string, string, string) (ports.Request, error) {
	if len(s.hub.requests) == 0 {
		return ports.Request{}, ports.ErrNotFound
	}
	return ports.Request{ID: "1", URL: "plant:1"}, nil
}

func (s *sharing) Open(context.Context, ports.OpenIn) (ports.Request, error) {
	if s.then != nil {
		s.then()
	}
	s.hub.opened++
	s.hub.requests = append(s.hub.requests, "proofmill/T-1")
	return ports.Request{ID: "1", URL: "plant:1"}, nil
}

// twoFactories returns two factories on one project, both with the setting.
func twoFactories(t *testing.T) (a, b *sharing) {
	t.Helper()
	h := &hub{}
	var list []*sharing
	for range 2 {
		s := &sharing{plant: &plant{}, hub: h, now: time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)}
		s.start(t)
		list = append(list, s)
	}
	list[1].repo = list[0].repo
	return list[0], list[1]
}

// round is one run of the factory. Each is a new process for everything on disk.
func (s *sharing) round(t *testing.T) Result {
	t.Helper()
	r := s.plant.router(t)
	r.forge = s
	var err error
	if r.reserved, err = reserve.Open(s.dir, r.scan, r.record); err != nil {
		t.Fatal(err)
	}
	r.reserved.Now = func() time.Time { return s.now }
	s.store = r.reserved
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func (s *sharing) count(t *testing.T, action string) (n int) {
	t.Helper()
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

// onServer is a ref of the shared repo, or "".
func (p *plant) onServer(ref string) string {
	out, _ := exec.Command("git", "-C", p.repo, "rev-parse", "--verify", "-q", ref).Output()
	return strings.TrimSpace(string(out))
}

func (p *plant) refs(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "-C", p.repo, "for-each-ref", "--format=%(refname)").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func (s *sharing) mine(t *testing.T) reserve.State {
	t.Helper()
	st, err := s.store.State(PlaceOf(s, "a/app"), "T-1")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// takes lets the other factory take the ticket over, as if this one had been silent for the whole wait.
func (s *sharing) takes(t *testing.T) {
	t.Helper()
	store, err := reserve.Open(s.dir, &outgoing.Gate{}, func(action, job string, detail any) error {
		_, err := s.log.Append("test", action, job, detail)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	store.Now = func() time.Time { return s.now }
	place := PlaceOf(s, "a/app")
	if _, err := store.Take(t.Context(), place, "T-1"); err == nil {
		return // nobody had it
	} else if !errors.As(err, new(*reserve.Busy)) {
		t.Fatalf("the other factory saw %v", err)
	}
	s.now = s.now.Add(reserve.Wait)
	if _, err := store.Take(t.Context(), place, "T-1"); err != nil {
		t.Fatal(err)
	}
}

func TestTwoFactoriesStartOnePlanner(t *testing.T) {
	a, b := twoFactories(t)
	var inside Result
	a.talk = func(context.Context) { inside = b.round(t) } // while the writer of a works
	if r := a.round(t); r.State != "opened" {
		t.Fatalf("a: %s: %s", r.State, r.Reason)
	}
	if inside.State != "waiting" || !strings.Contains(inside.Reason, "another factory has this ticket") {
		t.Errorf("b: %s: %s", inside.State, inside.Reason)
	}
	for range 3 { // the request is open, so the ticket stays with a
		if r := b.round(t); r.State != "waiting" {
			t.Errorf("b later: %s: %s", r.State, r.Reason)
		}
	}
	if a.plan.calls != 1 || b.plan.calls != 0 || b.build.calls != 0 || a.hub.opened != 1 {
		t.Errorf("planner of a %d, of b %d, writer of b %d, %d requests", a.plan.calls, b.plan.calls, b.build.calls, a.hub.opened)
	}
	if n, jobs, gates := b.count(t, reserve.Refused), b.count(t, "job.waiting"), b.count(t, "gate.start"); n != 1 || jobs != 1 || gates != 0 {
		t.Errorf("b wrote %d refusals, %d ends and %d starts for one ticket", n, jobs, gates)
	}
	if st := a.mine(t); !st.Mine() || !st.Open {
		t.Errorf("with an open request a knows %+v", st)
	}
}

func TestARefusedRefFailsTheJobWithItsReason(t *testing.T) {
	a, _ := twoFactories(t)
	hook := filepath.Join(a.repo, "hooks", "pre-receive")
	if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700), os.WriteFile(hook, []byte("#!/bin/sh\necho 'this account may not write here hush-hush'\nexit 1\n"), 0o700)); err != nil {
		t.Fatal(err)
	}
	r := a.round(t)
	if r.State != "failed" || !strings.Contains(r.Reason, "does not accept the reservation") || !strings.Contains(r.Reason, "this account may not write here") {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
	if strings.Contains(r.Reason, "another factory") || strings.Contains(r.Reason, "hush-hush") {
		t.Errorf("the reason says %s", r.Reason)
	}
	if a.plan.calls != 0 || a.count(t, reserve.WasLost)+a.count(t, reserve.Refused)+a.count(t, reserve.Taken) != 0 {
		t.Errorf("%d plans, and the log says something about the ticket", a.plan.calls)
	}
}

func TestTheOldOwnerPushesAndOpensNothing(t *testing.T) {
	t.Run("before the push", func(t *testing.T) {
		a, b := twoFactories(t)
		a.talk = func(context.Context) { b.takes(t) }
		r := a.round(t)
		if r.State != "failed" || !strings.Contains(r.Reason, "another factory has taken the ticket over") {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		if a.onServer("refs/heads/proofmill/T-1") != "" || a.hub.opened != 0 {
			t.Error("the old owner sent something")
		}
		if n := a.count(t, reserve.WasLost); n != 1 {
			t.Errorf("%d records of the loss", n)
		}
		if len(a.tries(t)) != 0 {
			t.Errorf("it used tries: %+v", a.tries(t))
		}
		// It is no result of the ticket, however often it happens: the next rounds only look whether it is free.
		for range 4 {
			if r := a.round(t); r.State != "waiting" || a.build.calls != 1 {
				t.Errorf("a later round: %s: %s, %d runs of the writer", r.State, r.Reason, a.build.calls)
			}
		}
		if n := a.count(t, reserve.WasLost); n != 1 {
			t.Errorf("%d records of the loss after more rounds", n)
		}
	})
	t.Run("between the push and the request", func(t *testing.T) {
		a, b := twoFactories(t)
		hook := filepath.Join(a.repo, "hooks", "post-receive") // it runs when the branch has arrived
		mark := filepath.Join(a.dir, "arrived")
		if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700),
			os.WriteFile(hook, []byte("#!/bin/sh\ngrep -q refs/heads/ && touch '"+mark+"'\nexit 0\n"), 0o700)); err != nil {
			t.Fatal(err)
		}
		forge := &arrival{sharing: a, mark: mark, then: func() { b.takes(t) }}
		r := a.plant.router(t)
		r.forge = forge
		var err error
		if r.reserved, err = reserve.Open(a.dir, r.scan, r.record); err != nil {
			t.Fatal(err)
		}
		r.reserved.Now = func() time.Time { return a.now }
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "failed" || !strings.Contains(got.Reason, "another factory has taken the ticket over") {
			t.Fatalf("%s: %s", got.State, got.Reason)
		}
		if a.onServer("refs/heads/proofmill/T-1") == "" || a.hub.opened != 0 {
			t.Errorf("%d requests, and the server has %q", a.hub.opened, a.refs(t))
		}
	})
	t.Run("before a repair", func(t *testing.T) {
		a, b := twoFactories(t)
		a.ci, a.writes = []string{"failed", "passed"}, []string{"new\n", "newer\n"}
		runs, head := 0, ""
		a.talk = func(context.Context) {
			if runs++; runs == 2 {
				head = a.head()
				b.takes(t)
			}
		}
		r := a.round(t)
		if runs != 2 || a.head() != head || !strings.Contains(r.Reason, "another factory has taken the ticket over") {
			t.Errorf("%s: %s, %d runs, the branch moved from %s to %s", r.State, r.Reason, runs, head, a.head())
		}
	})
}

// arrival runs something once the branch has arrived and before the next question to the server.
type arrival struct {
	*sharing
	mark string
	then func()
}

func (l *arrival) look() {
	if _, err := os.Stat(l.mark); err == nil && l.then != nil {
		then := l.then
		l.then = nil
		then()
	}
}

func (l *arrival) Remote(repo string) (string, []string, []string) { // asked before each step
	l.look()
	return l.sharing.Remote(repo)
}

func TestNoAnswerMeansNoWork(t *testing.T) {
	a, _ := twoFactories(t)
	away := a.repo + ".away"
	if err := os.Rename(a.repo, away); err != nil {
		t.Fatal(err)
	}
	r := a.round(t)
	if r.State != "failed" || !strings.Contains(r.Reason, "cannot be read") || strings.Contains(r.Reason, "another factory") {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
	if a.plan.calls != 0 || a.count(t, reserve.WasLost)+a.count(t, reserve.Refused) != 0 {
		t.Errorf("%d plans without a reservation", a.plan.calls)
	}
	if err := os.Rename(away, a.repo); err != nil {
		t.Fatal(err)
	}
	if r := a.round(t); r.State != "opened" {
		t.Errorf("when it is back: %s: %s", r.State, r.Reason)
	}

	// The server goes away during the work: nothing is sent, and nobody says that the ticket is lost.
	a, _ = twoFactories(t)
	away = a.repo + ".away"
	a.talk = func(context.Context) { os.Rename(a.repo, away) }
	r = a.round(t)
	if r.State != "failed" || strings.Contains(r.Reason, "another factory") || a.count(t, reserve.WasLost) != 0 || a.hub.opened != 0 {
		t.Errorf("away during the work: %s: %s", r.State, r.Reason)
	}
}

func TestNoSecondRequestAfterATakeover(t *testing.T) {
	a, b := twoFactories(t)
	if r := a.round(t); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	b.round(t)
	b.now = b.now.Add(reserve.Wait) // a is dead
	head := a.head()
	r := b.round(t)
	if r.State != "refused" || !strings.Contains(r.Reason, "plant:1") || !strings.Contains(r.Reason, "a person") {
		t.Errorf("with an open request: %s: %s", r.State, r.Reason)
	}
	if b.plan.calls != 0 || a.hub.opened != 1 || a.head() != head {
		t.Errorf("%d plans, %d requests", b.plan.calls, a.hub.opened)
	}
	if st := b.mine(t); !st.Mine() || !st.Open {
		t.Errorf("while the request is open b knows %+v", st)
	}

	// Only a branch is left.
	a, b = twoFactories(t)
	a.takes(t)
	if out, err := exec.Command("git", "-C", a.repo, "branch", "proofmill/T-1", "main").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	b.round(t)
	b.now = b.now.Add(reserve.Wait)
	if r := b.round(t); r.State != "refused" || !strings.Contains(r.Reason, "the branch proofmill/T-1") || b.plan.calls != 0 {
		t.Errorf("with a branch: %s: %s, %d plans", r.State, r.Reason, b.plan.calls)
	}

	// Nothing is left, so the ticket is done anew.
	a, b = twoFactories(t)
	a.takes(t)
	b.round(t)
	b.now = b.now.Add(reserve.Wait)
	if r := b.round(t); r.State != "opened" || b.count(t, reserve.TakenOver) != 1 {
		t.Errorf("with nothing: %s: %s", r.State, r.Reason)
	}
}

func TestWithoutTheSettingNoRefIsTouched(t *testing.T) {
	p := &plant{}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	if got := p.refs(t); got != "refs/heads/main\nrefs/heads/proofmill/T-1\n" {
		t.Errorf("the server has %q", got)
	}
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if strings.HasPrefix(r.Action, "reservation.") {
			t.Errorf("the log has %s", r.Action)
		}
	}
	if _, err := os.Stat(filepath.Join(p.dir, "reserve")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the data folder has reservations: %v", err)
	}
	if store, err := reservationsOf(ports.Env{}, nil); store != nil || err != nil {
		t.Errorf("a store without the setting: %v", err)
	}
}

// A ticket that ended for good is free for the other factory, and a job that only waits keeps it.
func TestATicketIsGivenBackAtItsEnd(t *testing.T) {
	a, _ := twoFactories(t)
	a.refused = "red"
	r := a.round(t)
	if r.State != "refused" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	if st := a.mine(t); st.Mine() || a.count(t, reserve.GivenBack) != 1 {
		t.Errorf("after the end a knows %+v", st)
	}
}

func TestOtherRoutersShareTheReservations(t *testing.T) {
	a, _ := twoFactories(t)
	a.round(t)
	r := a.plant.router(t)
	r.reserved = a.store
	r.forge = a
	if r.only("a/app").reserved != a.store {
		t.Error("only one repo: no reservations")
	}
	if got := ReservedIn(r.route, "bot_1", "b/b"); got != "b/b" || ReservedIn(r.route, "T-1", "b/b") != "a/app" {
		t.Errorf("an update is reserved in %s", got)
	}
	if !slices.Contains(r.route.To.Repos, "a/app") {
		t.Error("the route lost its repo")
	}
}
