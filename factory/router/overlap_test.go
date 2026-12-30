package router

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// shelf is the forge of a plant that also holds the request 7 of another ticket.
type shelf struct {
	*plant
	other string // its state; empty: it is gone
	err   error  // of the question about it
}

func (s *shelf) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	switch {
	case id != "7":
		return s.plant.State(ctx, repo, id)
	case s.err != nil:
		return ports.RequestState{}, s.err
	case s.other == "":
		return ports.RequestState{}, ports.ErrNotFound
	}
	return ports.RequestState{State: s.other}, errors.New("the token may not read the CI")
}

// broad plans these files.
type broad struct {
	ports.Planner
	files []string
}

func (b broad) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, used, err := b.Planner.Plan(ctx, in)
	p.Changes[0].Files = b.files
	return p, used, err
}

// overlapped is a plant whose jobs plan files while the request 7 is in the ledger.
type overlapped struct {
	*plant
	forge  *shelf
	leases *leases
	files  []string
	off    bool
}

func newOverlapped(t *testing.T, q ledger.Request, files ...string) *overlapped {
	t.Helper()
	p := &plant{}
	o := &overlapped{plant: p, forge: &shelf{plant: p, other: "open"}, leases: &leases{}, files: files}
	p.start(t)
	p.scheduler = o.leases
	q.Repo, q.ID, q.Where = "a/app", "7", ledger.Print(p.repo)
	if _, err := o.router(t).ledger.Opened(q); err != nil {
		t.Fatal(err)
	}
	return o
}

func (o *overlapped) do(t *testing.T) Result {
	t.Helper()
	o.looked = 0
	r := o.router(t)
	r.forge, r.planner, r.route.HoldOverlap = o.forge, broad{Planner: o.plant, files: o.files}, !o.off
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if o.leases.held != 0 {
		t.Errorf("%d leases are left", o.leases.held)
	}
	return r.Results()[0]
}

func (o *overlapped) waits(t *testing.T) {
	t.Helper()
	r := o.do(t)
	if r.State != "waiting" || !strings.Contains(r.Reason, "https://forge.example/7") || len(r.Requests) > 0 {
		t.Errorf("%s: %s %v", r.State, r.Reason, r.Requests)
	}
	if len(o.fed) > 0 || o.branched() || o.opened {
		t.Errorf("it wrote something: %d runs of the writer, branch %v, request %v", len(o.fed), o.branched(), o.opened)
	}
	if o.leases.taken == 0 {
		t.Error("it looked before it had the lease")
	}
}

func (o *overlapped) runs(t *testing.T) {
	t.Helper()
	if r := o.do(t); r.State != "opened" || len(o.fed) == 0 || !o.branched() {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
}

func TestOpenRequestHoldsOverlap(t *testing.T) {
	theirs := func(files ...string) ledger.Request {
		return ledger.Request{Ticket: "T-7", URL: "https://forge.example/7", Files: files}
	}
	for name, c := range map[string]struct {
		q     ledger.Request
		files []string
		set   func(*overlapped)
		waits bool
	}{
		"the same file":            {theirs("a", "x"), []string{"x"}, nil, true},
		"a folder of the plan":     {theirs("docs/deep/a.txt"), []string{"x", "docs/"}, nil, true},
		"a pattern of the plan":    {theirs("x1"), []string{"x*"}, nil, true},
		"switched off":             {theirs("x"), []string{"x"}, func(o *overlapped) { o.off = true }, false},
		"no overlap":               {theirs("y", "docs/a.txt"), []string{"x"}, nil, false},
		"a Markdown file":          {theirs("README.md"), []string{"x", "README.md"}, nil, false},
		"the same ticket":          {ledger.Request{Ticket: "T-1", URL: "https://forge.example/7", Files: []string{"x"}}, []string{"x"}, nil, false},
		"merged":                   {theirs("x"), []string{"x"}, func(o *overlapped) { o.forge.other = "merged" }, false},
		"closed":                   {theirs("x"), []string{"x"}, func(o *overlapped) { o.forge.other = "closed" }, false},
		"deleted":                  {theirs("x"), []string{"x"}, func(o *overlapped) { o.forge.other = "" }, false},
		"of an older version":      {ledger.Request{}, []string{"x"}, nil, false},
		"a file that nobody holds": {theirs("x"), []string{"x"}, func(o *overlapped) { o.cfg.Features["scheduler"] = shares("x") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOverlapped(t, c.q, c.files...)
			if c.set != nil {
				c.set(o)
			}
			if c.waits {
				o.waits(t)
			} else {
				o.runs(t)
			}
		})
	}

	t.Run("it starts after the merge", func(t *testing.T) {
		o := newOverlapped(t, theirs("x"), "x")
		log := filepath.Join(o.dir, "audit.jsonl")
		o.waits(t)
		before, _ := os.ReadFile(log)
		o.waits(t)
		if after, _ := os.ReadFile(log); len(after) != len(before) {
			t.Errorf("a job that still waits wrote to the audit log: %s", after[len(before):])
		}
		if o.plan.calls != 1 {
			t.Errorf("%d plans", o.plan.calls)
		}
		starts := o.count(t, "gate.start")
		o.forge.other = "merged"
		o.runs(t)
		if o.plan.calls != 1 || o.count(t, "gate.start") != starts+1 {
			t.Errorf("%d plans, %d starts in the log after %d", o.plan.calls, o.count(t, "gate.start"), starts)
		}
		// What it opened holds the next job.
		list, err := o.router(t).ledger.Requests()
		want := ledger.Request{Repo: "a/app", ID: "1", Where: ledger.Print(o.repo), Ticket: "T-1", URL: "plant:1", Files: []string{"x"}}
		if err != nil || len(list) == 0 || !reflect.DeepEqual(list[len(list)-1], want) {
			t.Errorf("the ledger has %+v: %v", list, err)
		}
	})

	t.Run("a forge that does not answer", func(t *testing.T) {
		o := newOverlapped(t, theirs("x"), "x")
		o.waits(t)
		o.forge.err = ports.Final(errors.New("no answer"))
		if r := o.do(t); r.State != "failed" || len(o.fed) > 0 {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
		o.forge.err = nil
		told := o.count(t, "job.waiting")
		o.waits(t)
		if o.count(t, "job.waiting") != told+1 {
			t.Error("the log ends with the failure, although the job waits")
		}
	})

	t.Run("its own request is open already", func(t *testing.T) {
		o := newOverlapped(t, theirs("x"), "x")
		o.opened = true
		r := o.router(t)
		r.route.To.Repos = append(r.route.To.Repos, "a/other") // so that only the plan tells which requests are enough
		r.forge, r.route.HoldOverlap = &halfOpen{shelf: o.forge}, true
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "exists" || len(o.fed) > 0 {
			t.Errorf("%s: %s", got.State, got.Reason)
		}
	})
}

// The forge did not open the request of finished work, and another ticket got one for the same file before
// the next run.
func TestOpenRequestHoldsFinishedWork(t *testing.T) {
	finished := func(t *testing.T) (o *overlapped, written int, head string) {
		t.Helper()
		theirs := ledger.Request{Ticket: "T-7", URL: "https://forge.example/7", Files: []string{"x"}}
		o = newOverlapped(t, theirs, "x")
		o.forge.other = "closed" // not there yet, and the first run takes it out of the ledger
		o.open = step{n: 1, err: ports.Final(errors.New("no answer"))}
		if r := o.do(t); r.State != "failed" || o.opened || len(o.fed) == 0 {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		o.forge.other = "open"
		theirs.Repo, theirs.ID, theirs.Where = "a/app", "7", ledger.Print(o.repo)
		if added, err := o.router(t).ledger.Opened(theirs); err != nil || !added {
			t.Fatalf("the other request is new: %v, %v", added, err)
		}
		return o, len(o.fed), o.head()
	}
	waits := func(t *testing.T, o *overlapped, head string) {
		t.Helper()
		taken := o.leases.taken
		r := o.do(t)
		if r.State != "waiting" || !strings.Contains(r.Reason, "https://forge.example/7 of T-7") || len(r.Requests) > 0 {
			t.Errorf("%s: %s %v", r.State, r.Reason, r.Requests)
		}
		if o.opened || o.head() != head {
			t.Errorf("it wrote to the forge: request %v, branch %s, before %s", o.opened, o.head(), head)
		}
		if o.leases.taken == taken {
			t.Error("it looked before it had the lease")
		}
	}

	t.Run("it waits, and is delivered after the merge", func(t *testing.T) {
		o, written, head := finished(t)
		waits(t, o, head)
		log := filepath.Join(o.dir, "audit.jsonl")
		before, _ := os.ReadFile(log)
		waits(t, o, head)
		if after, _ := os.ReadFile(log); len(after) != len(before) {
			t.Errorf("a job that still waits wrote to the audit log: %s", after[len(before):])
		}
		resumed := o.count(t, "publish.resume")
		o.forge.other = "merged"
		if r := o.do(t); r.State != "opened" || !o.opened {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
		if len(o.fed) != written || o.plan.calls != 1 {
			t.Errorf("the finished work was done again: %d runs of the writer after %d, %d plans", len(o.fed), written, o.plan.calls)
		}
		if n := o.count(t, "publish.resume"); n != resumed+1 {
			t.Errorf("%d resumes in the log after %d", n, resumed)
		}
	})

	t.Run("nothing reaches the forge", func(t *testing.T) {
		o, _, _ := finished(t)
		o.git(t, o.repo, "update-ref", "-d", "refs/heads/proofmill/T-1") // as when the push failed
		waits(t, o, o.head())
	})

	t.Run("switched off", func(t *testing.T) {
		o, _, head := finished(t)
		waits(t, o, head)
		o.off = true
		if r := o.do(t); r.State != "opened" || !o.opened {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
	})

	t.Run("its own request is open already", func(t *testing.T) {
		o, _, _ := finished(t)
		o.opened = true // only the answer of the forge got lost
		if r := o.do(t); r.State != "opened" {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
	})
}

// second is the tracker of the ticket T-2.
type second struct{ ports.Intake }

func (second) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: "T-2", Title: "two", Author: "ann", URL: "file:2"}, nil, nil
}

// bell rings when a job asks for its lease.
type bell struct {
	ports.Scheduler
	rung chan struct{}
}

func (b bell) Acquire(ctx context.Context, job string, areas []string) (func(), error) {
	close(b.rung)
	return b.Scheduler.Acquire(ctx, job, areas)
}

// The ledger knows nothing of the first request while the forge opens it. The second job comes in
// exactly then, with the real scheduler.
func TestOpenRequestHoldsAJobAtTheSameTime(t *testing.T) {
	for name, resumed := range map[string]bool{"in one run": false, "delivered by a later run": true} {
		t.Run(name, func(t *testing.T) {
			first, other := &plant{}, &plant{}
			first.start(t)
			other.start(t)
			other.dir, other.repo, other.log = first.dir, first.repo, first.log // one factory and one repo
			book, err := scheduler.Open(filepath.Join(first.dir, "leases"))
			if err != nil {
				t.Fatal(err)
			}
			defer book.Close()
			first.scheduler = book

			if resumed { // the work is finished, and the forge does not open the request
				first.open = step{n: 1, err: ports.Final(errors.New("no answer"))}
				if r := first.run(t.Context(), t); r.State != "failed" || first.opened {
					t.Fatalf("%s: %s", r.State, r.Reason)
				}
			}

			b := other.router(t)
			b.Intake, b.route.HoldOverlap = second{}, true
			asks, ended := make(chan struct{}), make(chan struct{})
			b.scheduler = bell{book, asks}
			first.then = func() {
				stopped, stop := context.WithCancel(t.Context())
				stop()
				if free, err := book.Acquire(stopped, "T-3", []string{"a/app:x"}); err == nil {
					free()
					t.Error("the files are free before the request is in the ledger")
				}
				go func() {
					defer close(ended)
					b.Do(t.Context(), domain.Issue{Identifier: "2"})
				}()
				select {
				case <-asks:
				case <-ended:
				}
			}
			a := first.router(t)
			a.route.HoldOverlap = true
			a.Do(t.Context(), domain.Issue{Identifier: "1"})
			if r := a.Results()[0]; r.State != "opened" {
				t.Fatalf("the first job: %s: %s", r.State, r.Reason)
			}
			select {
			case <-ended:
			case <-time.After(time.Minute):
				t.Fatal("the second job hangs")
			}
			if r := b.Results()[0]; r.State != "waiting" || !strings.Contains(r.Reason, "plant:1 of T-1") || len(other.fed) > 0 || other.opened {
				t.Errorf("the second job: %s: %s, %d runs of the writer", r.State, r.Reason, len(other.fed))
			}
		})
	}
}

// halfOpen has no request in a/other.
type halfOpen struct{ *shelf }

func (h *halfOpen) Find(ctx context.Context, repo, base, branch string) (ports.Request, error) {
	if repo == "a/other" {
		return ports.Request{}, ports.ErrNotFound
	}
	return h.shelf.Find(ctx, repo, base, branch)
}

func shares(files ...any) config.Feature {
	return config.Feature{On: true, Settings: map[string]any{"shared": files}}
}

// branched reports whether the job pushed its branch.
func (o *overlapped) branched() bool { return !strings.HasPrefix(o.head(), "refs/") }
