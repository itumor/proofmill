package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// queued is a writer that finds the usage limit of its model in its first runs. Before, it leaves half a file.
type queued struct {
	builder
	limits int
	met    func() *ports.Pause
	runs   []time.Time
	left   int // files that an earlier run left in the result folder
}

func (q *queued) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	q.runs = append(q.runs, time.Now())
	list, err := os.ReadDir(r.Result)
	if err != nil {
		return ports.Outcome{}, err
	}
	q.left += len(list)
	if len(q.runs) <= q.limits {
		return ports.Outcome{}, errors.Join(fmt.Errorf("the worker ended with exit code 1; %w", q.met()), os.WriteFile(r.Result+"/half", nil, 0o600))
	}
	return q.builder.Run(ctx, r)
}

func (p *plant) queued(t *testing.T, limits int, met func() *ports.Pause) (*Router, *queued) {
	t.Helper()
	p.start(t)
	r := p.router(t)
	q := &queued{builder: builder{plant: p}, limits: limits, met: met}
	r.writer = q
	return r, q
}

func TestThreeJobsWaitForOneLimit(t *testing.T) {
	const jobs = 3
	var all sync.WaitGroup
	all.Add(jobs)
	end := sync.OnceValue(func() time.Time { return time.Now().Add(300 * time.Millisecond) })
	met := func() *ports.Pause { // all three are at the writer when the limit comes
		all.Done()
		all.Wait()
		return &ports.Pause{Model: "m", Until: end()}
	}
	var plants [jobs]*plant
	var routers [jobs]*Router
	var writers [jobs]*queued
	for i := range jobs {
		plants[i] = &plant{}
		routers[i], writers[i] = plants[i].queued(t, 1, met)
	}
	var over sync.WaitGroup
	for _, r := range routers {
		over.Go(func() { r.Do(t.Context(), domain.Issue{Identifier: "1"}) })
	}
	over.Wait()
	for i, p := range plants {
		q := writers[i]
		if r := routers[i].Results()[0]; r.State != "opened" {
			t.Errorf("job %d: %s: %s", i, r.State, r.Reason)
		}
		if got := p.tries(t); len(got) != 0 {
			t.Errorf("job %d used tries: %+v", i, got)
		}
		if len(q.runs) != 2 || q.runs[1].Before(end()) {
			t.Errorf("job %d: runs at %v, the limit ended at %v", i, q.runs, end())
		}
		if q.left != 0 {
			t.Errorf("job %d: a run found files of the one before", i)
		}
		if p.plan.calls != 1 { // the same step goes on
			t.Errorf("job %d: %d plans", i, p.plan.calls)
		}
	}
}

// More limits than tries, and none of them counts. The tries are all left for a real error.
func TestLimitWithoutATimeIsAskedAgain(t *testing.T) {
	old := ports.PauseInterval
	if old != 15*time.Minute {
		t.Error("the interval is", old)
	}
	ports.PauseInterval = 50 * time.Millisecond
	defer func() { ports.PauseInterval = old }()
	p := &plant{build: step{n: 3, err: errors.New("the model broke off")}}
	r, q := p.queued(t, 5, func() *ports.Pause { return &ports.Pause{Model: "m"} })
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if got := r.Results()[0]; got.State != "opened" || len(q.runs) != 5+3+1 {
		t.Fatalf("%s: %s, %d runs", got.State, got.Reason, len(q.runs))
	}
	for i := range 5 {
		if d := q.runs[i+1].Sub(q.runs[i]); d < ports.PauseInterval {
			t.Errorf("asked again after %s", d)
		}
	}
	if got := p.tries(t); len(got) != 3 || got[0].Try != 1 {
		t.Errorf("records %+v", got)
	}
}

func TestAStopEndsTheWait(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	p := &plant{}
	r, q := p.queued(t, 1, func() *ports.Pause {
		time.AfterFunc(50*time.Millisecond, stop)
		return &ports.Pause{Model: "m", Until: time.Now().Add(time.Hour)}
	})
	r.Do(ctx, domain.Issue{Identifier: "1"})
	if got := r.Results()[0]; got.State != "failed" || !strings.Contains(got.Reason, "usage limit") || len(q.runs) != 1 {
		t.Errorf("%+v, %d runs", got, len(q.runs))
	}
}

func TestAnotherReasonIsNoPause(t *testing.T) {
	limit := &ports.Pause{Model: "m"}
	if paused(t.Context(), fmt.Errorf("x: %w", limit)) != limit {
		t.Error("control: the pause is not found")
	}
	for _, err := range []error{nil, errors.New("status 429: slow down"), ports.Final(limit), fmt.Errorf("%w; %w", audit.ErrLimit, limit)} {
		if paused(t.Context(), err) != nil {
			t.Error("waits after", err)
		}
	}
}

// The text of a usage limit holds the status 429, like that of a forge that asks to slow down. It is no
// outage: the requests are open, but the wait has no end after an hour and the forge is not to blame.
func TestALimitIsNoOutageOfTheForge(t *testing.T) {
	j := &job{Router: &Router{cfg: &config.Config{}}, public: true} // without a log: a record of an outage would panic
	limit := fmt.Errorf("the worker ended; the last call to the model failed: the model server answered with status 429; %w", &ports.Pause{Model: "m", Until: time.Now()})
	if !away(t.Context(), limit) || !j.waits("conflict") {
		t.Fatal("control: the text alone would be an outage")
	}
	runs := 0
	err := j.retry(t.Context(), "conflict", func() (string, error) {
		if runs++; runs == 1 {
			return "", limit
		}
		return "", nil
	})
	if err != nil || runs != 2 || j.away != 0 || j.tries != 0 {
		t.Errorf("%v, %d runs, %s away, %d tries", err, runs, j.away, j.tries)
	}
}
