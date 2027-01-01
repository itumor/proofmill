package reserve

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/outgoing"
)

// server is a bare repo on this disk.
type server struct {
	t *testing.T
	Place
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{t, Place{Repo: "a/app", URL: filepath.Join(t.TempDir(), "repo.git")}}
	if out, err := exec.Command("git", "init", "-q", "--bare", s.URL).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	return s
}

func (s *server) git(args ...string) string {
	s.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", s.URL}, args...)...).CombinedOutput()
	if err != nil {
		s.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// tip is the commit on the ref of T-1, or "".
func (s *server) tip() string {
	out, _ := exec.Command("git", "-C", s.URL, "rev-parse", "--verify", "-q", Refs+"T-1").Output()
	return strings.TrimSpace(string(out))
}

// hook makes the server refuse every push with these words.
func (s *server) hook(words string) (remove func()) {
	s.t.Helper()
	file := filepath.Join(s.URL, "hooks", "pre-receive")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("#!/bin/sh\necho '"+words+"'\nexit 1\n"), 0o700)); err != nil {
		s.t.Fatal(err)
	}
	return func() { os.Remove(file) }
}

// factory is one data folder with its own clock.
type factory struct {
	*Store
	t    *testing.T
	s    *server
	data string
	now  time.Time
	log  []string
	said []Event
}

func (s *server) factory(at time.Time) *factory {
	s.t.Helper()
	f := &factory{t: s.t, s: s, data: s.t.TempDir(), now: at}
	f.restart()
	return f
}

// restart opens the folder anew, as another process does.
func (f *factory) restart() {
	f.t.Helper()
	store, err := Open(f.data, &outgoing.Gate{}, func(action, job string, detail any) error {
		f.log, f.said = append(f.log, action), append(f.said, detail.(Event))
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	store.Now = func() time.Time { return f.now }
	f.Store = store
}

func (f *factory) take() (bool, error) { return f.Take(f.t.Context(), f.s.Place, "T-1") }
func (f *factory) renewal() error      { return f.Renew(f.t.Context(), f.s.Place, "T-1") }

func (f *factory) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *factory) state() State {
	f.t.Helper()
	st, err := f.State(f.s.Place, "T-1")
	f.must(err)
	return st
}

func (f *factory) records(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.log, want) {
		f.t.Errorf("records %q, not %q", f.log, want)
	}
}

func isBusy(err error) bool { return errors.As(err, new(*Busy)) }

var noon = time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)

func TestTheLoserOfARaceNeverHeldIt(t *testing.T) {
	s := newServer(t)
	a, b := s.factory(noon), s.factory(noon.Add(-5*time.Hour)) // the clocks of two computers need not agree
	push := b.push
	b.push = func(ctx context.Context, r outgoing.Reservation) (bool, error) { // a is faster, after b saw no ref
		b.push = push
		if _, err := a.take(); err != nil {
			t.Fatal(err)
		}
		return push(ctx, r)
	}
	if _, err := b.take(); !isBusy(err) {
		t.Fatalf("the loser: %v", err)
	}
	if st := b.state(); st.Held != "" || st.Pending != nil || st.Lost || st.Seen != s.tip() {
		t.Errorf("the loser knows %+v", st)
	}
	for range 3 { // later rounds
		b.now = b.now.Add(time.Minute)
		if _, err := b.take(); !isBusy(err) || IsLost(err) {
			t.Fatalf("a later round: %v", err)
		}
	}
	if err := b.renewal(); !isBusy(err) {
		t.Errorf("a step of the loser: %v", err)
	}
	a.records(Taken)
	b.records(Refused)
	if b.said[0].Factory != a.name || b.said[0].Commit != s.tip() {
		t.Errorf("the record says %+v", b.said[0])
	}
	if err := a.renewal(); err != nil {
		t.Errorf("the winner: %v", err)
	}

	// Both push at the same time, and the server says no to one of them.
	for range 5 {
		s := newServer(t)
		a, b := s.factory(noon), s.factory(noon)
		answers := make(chan error, 2)
		for _, f := range []*factory{a, b} {
			go func() { _, err := f.take(); answers <- err }()
		}
		one, two := <-answers, <-answers
		if (one == nil) == (two == nil) || !isBusy(errors.Join(one, two)) {
			t.Fatalf("two at once: %v and %v", one, two)
		}
		log := slices.Concat(a.log, b.log)
		if slices.Sort(log); !slices.Equal(log, []string{Refused, Taken}) {
			t.Errorf("two at once: records %q", log)
		}
	}
}

func TestARefusedRefIsNoLoss(t *testing.T) {
	s := newServer(t)
	f := s.factory(noon)
	remove := s.hook("only people with the role maintainer may do this")
	_, err := f.take()
	if err == nil || isBusy(err) || IsLost(err) || !strings.Contains(err.Error(), "does not accept the reservation") || !strings.Contains(err.Error(), "role maintainer") {
		t.Fatalf("a refused first push: %v", err)
	}
	if st := f.state(); st.Held != "" || st.Pending != nil || st.Seen != "" || st.Lost {
		t.Errorf("it knows %+v", st)
	}
	remove()
	if _, err := f.take(); err != nil {
		t.Fatal(err)
	}
	held := f.state().Held
	remove = s.hook("only people with the role maintainer may do this")
	if err := f.renewal(); err == nil || isBusy(err) || IsLost(err) || !strings.Contains(err.Error(), "role maintainer") {
		t.Errorf("a refused renewal: %v", err)
	}
	if f.state().Held != held || s.tip() != held {
		t.Error("a refused renewal changed what is ours")
	}
	remove()
	f.must(f.renewal())

	// A server that does not answer says nothing either.
	away := s.URL + ".away"
	f.must(os.Rename(s.URL, away))
	held = f.state().Held
	if err := f.renewal(); err == nil || isBusy(err) || IsLost(err) {
		t.Errorf("no answer: %v", err)
	}
	if f.state().Held != held {
		t.Error("no answer changed what is ours")
	}
	f.must(os.Rename(away, s.URL))
	f.must(f.renewal())
	f.records(Taken)
}

func TestALostAnswerIsSettledByTheRef(t *testing.T) {
	for name, arrives := range map[string]bool{"the push arrived": true, "the push did not arrive": false} {
		for _, restart := range []bool{false, true} {
			for _, first := range []bool{true, false} {
				t.Run(name, func(t *testing.T) {
					s := newServer(t)
					f := s.factory(noon)
					if !first {
						f.take()
						f.now = f.now.Add(Pause)
					}
					push := f.push
					f.push = func(ctx context.Context, r outgoing.Reservation) (bool, error) {
						f.push = push
						if arrives {
							if _, err := push(ctx, r); err != nil {
								t.Fatal(err)
							}
						}
						return true, errors.New("the connection was closed")
					}
					before := f.state().Held
					do := func() error { _, err := f.take(); return err }
					if !first {
						do = f.renewal
					}
					if err := do(); err == nil || isBusy(err) || IsLost(err) {
						t.Fatalf("without an answer: %v", err)
					}
					if st := f.state(); st.Pending == nil || st.Held != before {
						t.Fatalf("without an answer it knows %+v", st)
					}
					if restart {
						f.restart()
					}
					if err := do(); err != nil {
						t.Fatalf("after it: %v", err)
					}
					if st := f.state(); st.Pending != nil || st.Held != s.tip() || st.Lost {
						t.Errorf("after it: %+v", st)
					}
					f.records(Taken)
				})
			}
		}
	}

	// Somebody else was faster, and the answer was lost too: it was never ours.
	s := newServer(t)
	a, b := s.factory(noon), s.factory(noon)
	b.push = func(ctx context.Context, r outgoing.Reservation) (bool, error) {
		a.take()
		return true, errors.New("the connection was closed")
	}
	if _, err := b.take(); err == nil || isBusy(err) {
		t.Fatalf("no answer: %v", err)
	}
	b.restart()
	if _, err := b.take(); !isBusy(err) {
		t.Errorf("after it: %v", err)
	}
	b.records(Refused)
}

func TestTakeoverOnlyAfterTheWholeWait(t *testing.T) {
	s := newServer(t)
	a, b := s.factory(noon), s.factory(noon.Add(100*time.Hour))
	a.take()
	busy := func(after time.Duration, what string) {
		t.Helper()
		b.now = b.now.Add(after)
		if _, err := b.take(); !isBusy(err) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	busy(0, "the first look")
	busy(Wait-time.Second, "a second too early")
	a.now = a.now.Add(Wait)
	a.must(a.renewal())
	busy(time.Hour, "a new commit begins the wait anew")
	busy(Wait-time.Second, "again a second too early")
	b.restart()
	busy(0, "after a restart")
	busy(-time.Hour, "the clock went back")
	busy(Wait-time.Second, "a second too early after that")
	b.now = b.now.Add(time.Second)
	look, err := b.take()
	if err != nil || !look {
		t.Fatalf("after the wait: %v, look %v", err, look)
	}
	b.records(Refused, TakenOver)
	if look, err := b.take(); err != nil || !look {
		t.Errorf("until somebody looked: %v, look %v", err, look)
	}
	b.must(b.Looked(t.Context(), s.Place, "T-1"))
	if look, err := b.take(); err != nil || look {
		t.Errorf("after that: %v, look %v", err, look)
	}

	// A ticket that was given back is free at once.
	b.must(b.Free(t.Context(), s.Place, "T-1"))
	if look, err := a.take(); err != nil || !look {
		t.Errorf("a free ticket: %v, look %v", err, look)
	}
	b.records(Refused, TakenOver, GivenBack)
	a.records(Taken, WasLost, Taken)
}

func TestALateRenewalIsRefused(t *testing.T) {
	s := newServer(t)
	s.git("config", "receive.denyNonFastForwards", "true")
	s.git("config", "receive.denyDeletes", "true")
	a, b := s.factory(noon), s.factory(noon)
	a.take()
	a.now = a.now.Add(Pause)
	b.take()
	push := a.push
	a.push = func(ctx context.Context, r outgoing.Reservation) (bool, error) { // a sees its own commit, and then b takes over
		a.push = push
		b.now = b.now.Add(Wait)
		if _, err := b.take(); err != nil {
			t.Fatal(err)
		}
		return push(ctx, r)
	}
	if err := a.renewal(); !IsLost(err) {
		t.Fatalf("a late renewal: %v", err)
	}
	if st := a.state(); st.Mine() || !st.Lost || st.Seen != s.tip() || !IsLost(st.Gone()) {
		t.Errorf("a knows %+v", st)
	}
	for range 2 {
		a.restart()
		if err := a.renewal(); !IsLost(err) {
			t.Errorf("again: %v", err)
		}
		a.must(a.Tend(t.Context(), s.Place, "T-1"))
		a.must(a.Free(t.Context(), s.Place, "T-1"))
	}
	if b.state().Held != s.tip() || b.renewal() != nil {
		t.Error("b does not have the ticket any more")
	}
	a.records(Taken, WasLost)
	b.records(Refused, TakenOver)
}

func TestTheCommitHoldsOnlyNameAndKey(t *testing.T) {
	s := newServer(t)
	f := s.factory(noon)
	f.take()
	f.must(f.renewal())
	empty := s.git("hash-object", "-t", "tree", "/dev/null")
	check := func(want string) {
		t.Helper()
		if got := s.git("log", "-1", "--format=%T|%an|%ae|%at|%cn|%ce|%ct|%B", Refs+"T-1"); got != empty+"|proofmill|proofmill@localhost|946684800|proofmill|proofmill@localhost|946684800|"+want {
			t.Errorf("the commit holds %q", got)
		}
	}
	check("T-1 " + f.name)
	if !validName.MatchString(f.name) {
		t.Errorf("the name is %q", f.name)
	}
	if host, err := os.Hostname(); err == nil && len(host) > 3 && strings.Contains(f.name, host) {
		t.Error("the name says which computer it is")
	}
	old := f.name
	f.restart()
	if f.name != old || s.factory(noon).name == old {
		t.Error("a name must stay, and no two factories have the same")
	}
	f.must(f.Free(t.Context(), s.Place, "T-1"))
	check("T-1")
	if n := s.git("rev-list", "--count", Refs+"T-1"); n != "3" {
		t.Errorf("%s commits on the ref", n)
	}
	if refs := s.git("for-each-ref", "--format=%(refname)"); refs != Refs+"T-1" {
		t.Errorf("the server has %q", refs)
	}
	if raw, err := json.Marshal(f.said); err != nil || strings.Contains(string(raw), s.URL) {
		t.Errorf("the records hold the address: %s, %v", raw, err)
	}
}

// What nobody cares for any more is given back, and what the server did not hear is said again.
func TestTend(t *testing.T) {
	s := newServer(t)
	f := s.factory(noon)
	f.take()
	tend := func() { t.Helper(); f.must(f.Tend(t.Context(), s.Place, "T-1")) }
	first := s.tip()
	if tend(); s.tip() == first || f.state().Held != s.tip() {
		t.Error("it was not renewed")
	}
	f.must(f.Opened(t.Context(), s.Place, "T-1"))
	f.now = f.now.Add(stale + time.Hour)
	if tend(); !f.state().Mine() {
		t.Error("the ticket of an open request was given back")
	}
	f.must(f.change(t.Context(), s.Place, "T-1", func(st *State) { st.Open = false }))
	if tend(); f.state().Mine() {
		t.Error("nobody uses it, and it is not given back")
	}
	f.take()
	remove := s.hook("no")
	if err := f.Free(t.Context(), s.Place, "T-1"); err == nil {
		t.Error("the server said no, and nobody heard of it")
	}
	remove()
	if tend(); f.state().Mine() || f.state().Freed != s.tip() {
		t.Error("a ticket that is done was not given back later")
	}
	if list, err := f.Mine(); err != nil || len(list) != 0 {
		t.Errorf("still ours: %+v, %v", list, err)
	}
	f.records(Taken, GivenBack, Taken, GivenBack)
}

// A request from before the setting has no reservation. Its first merge takes one, unless somebody else has it.
func TestKeep(t *testing.T) {
	s := newServer(t)
	a, b := s.factory(noon), s.factory(noon)
	if err := a.renewal(); err == nil || IsLost(err) || isBusy(err) || s.tip() != "" {
		t.Errorf("a renewal without a reservation: %v", err)
	}
	a.must(a.Keep(t.Context(), s.Place, "T-1"))
	a.must(a.Keep(t.Context(), s.Place, "T-1"))
	if err := b.Keep(t.Context(), s.Place, "T-1"); !isBusy(err) {
		t.Errorf("the other factory: %v", err)
	}
	a.records(Taken)
}
