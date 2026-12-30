package router

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// queue is a tracker with several tickets, and the forge that has their requests.
type queue struct {
	ports.Intake
	ports.Forge
	tickets map[string]*ports.Found
	state   map[string]string // of the request of a branch
	down    int               // so many questions get no answer
	asked   int
}

func (q *queue) Ticket(_ context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: i.Identifier, Title: "one", Author: "ann", URL: "file:1", Labels: q.tickets[i.Identifier].Labels}, nil, nil
}

func (q *queue) FindTicket(_ context.Context, key string) (ports.Found, error) {
	if q.asked++; q.asked <= q.down {
		return ports.Found{}, errors.New("the tracker does not answer")
	}
	if t := q.tickets[strings.ToUpper(key)]; t != nil {
		return *t, nil
	}
	return ports.Found{}, ports.ErrNotFound
}

func (*queue) Remote(repo string) (string, []string, []string) { return repo, nil, nil }
func (*queue) Base(context.Context, string) (string, error)    { return "main", nil }
func (q *queue) Find(_ context.Context, _, _, branch string) (ports.Request, error) {
	if q.state[branch] == "" {
		return ports.Request{}, ports.ErrNotFound
	}
	return ports.Request{ID: branch}, nil
}
func (q *queue) State(_ context.Context, _, id string) (ports.RequestState, error) {
	return ports.RequestState{State: q.state[id]}, errors.New("403 Forbidden: the CI") // which does not matter
}

// line is a factory with a queue. Each run is a new one, as after a restart.
type line struct {
	*queue
	t       *testing.T
	dir     string
	planner *moody
	gate    *person
	cfg     *config.Config
	intake  ports.Intake
}

func newLine(t *testing.T, labels map[string]string) *line {
	q := &queue{tickets: map[string]*ports.Found{}, state: map[string]string{}}
	for key, l := range labels {
		q.tickets[key] = &ports.Found{Key: key, Labels: strings.Fields(l)}
	}
	return &line{q, t, t.TempDir(), &moody{}, &person{}, &config.Config{Features: map[string]config.Feature{"after_labels": {On: true}}}, q}
}

func (l *line) log() *audit.Log {
	l.t.Helper()
	log, err := audit.Open(filepath.Join(l.dir, "audit.jsonl"))
	if err != nil {
		l.t.Fatal(err)
	}
	return log
}

func (l *line) run(key, want string) {
	l.t.Helper()
	book, err := ledger.Open(filepath.Join(l.dir, "route"))
	if err != nil {
		l.t.Fatal(err)
	}
	r := &Router{cfg: l.cfg, log: l.log(), actor: "test", Intake: l.intake, planner: l.planner, gates: l.gate, forge: l.queue, ledger: book}
	r.route.To.Repos = []string{"a/app"}
	r.Do(l.t.Context(), domain.Issue{Identifier: key})
	if got := r.Results()[0]; got.State+" "+got.Reason != want {
		l.t.Errorf("%s: got %q %q, want %q", key, got.State, got.Reason, want)
	}
}

func (l *line) plans(want int) {
	l.t.Helper()
	if l.planner.calls != want {
		l.t.Errorf("%d plans, want %d", l.planner.calls, want)
	}
}

// ends returns the ends of all jobs in the log.
func (l *line) ends() string {
	l.t.Helper()
	recs, err := l.log().Records()
	if err != nil {
		l.t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		var d struct{ Result Result }
		if strings.HasPrefix(r.Action, "job.") {
			if err := json.Unmarshal(r.Detail, &d); err != nil {
				l.t.Fatal(err)
			}
			out = append(out, r.Action+" "+d.Result.Reason)
		}
	}
	return strings.Join(out, "; ")
}

const started = "waiting a person decides" // a ticket that got its plan

func TestAfterWaitsUntilClosed(t *testing.T) {
	l := newLine(t, map[string]string{"T-1": "factory after:t-2 After:T-3", "T-2": "", "T-3": ""}) // adapters lower the labels
	l.down = 1                                                                                     // the normal retry
	l.cfg.Limits = map[string]float64{"repair_rounds": 1}
	l.run("T-1", "waiting waits for T-2 and T-3")
	l.tickets["T-3"].Closed = true
	l.run("T-1", "waiting waits for T-2")
	l.plans(0)
	l.tickets["T-2"].Closed = true
	l.run("T-1", started)
	l.plans(1)
}

func TestAfterStartsOnceMerged(t *testing.T) {
	l := newLine(t, map[string]string{"T-1": "after:t-2", "T-2": ""})
	for _, state := range []string{"", "open", "closed"} {
		l.state["proofmill/T-2"] = state
		l.run("T-1", "waiting waits for T-2")
	}
	l.plans(0)
	l.state["proofmill/T-2"] = "merged"
	l.run("T-1", started)
	l.plans(1)
}

func TestAfterItselfIsRefused(t *testing.T) {
	l := newLine(t, map[string]string{"T-1": "after:t-1"})
	l.run("T-1", "refused refused: T-1 has the label after:t-1, so it would wait for itself")
	l.plans(0)
	l.tickets["T-1"].Labels = nil // the refusal must not last
	l.run("T-1", started)
}

func TestAfterCycleOfTwoIsRefused(t *testing.T) {
	l := newLine(t, map[string]string{"T-1": "after:t-2", "T-2": "after:t-1"})
	l.run("T-1", "refused refused: T-1 and T-2 wait for each other, so take the after: label away from one of them")
	l.run("T-2", "refused refused: T-2 and T-1 wait for each other, so take the after: label away from one of them")
	l.plans(0)
	l.tickets["T-2"].Labels = nil
	l.run("T-2", started)
	l.run("T-1", "waiting waits for T-2")
	l.tickets["T-2"].Labels, l.tickets["T-2"].Closed = []string{"after:t-1"}, true // a closed ticket waits for nobody
	l.run("T-1", started)
}

func TestAfterUnknownKeyIsRefused(t *testing.T) {
	l := newLine(t, map[string]string{"T-1": "after:t-2 after:t-9", "T-2": "", "T-3": "after:"})
	l.run("T-1", "refused refused: T-1 has the label after:t-9, but the tracker of this route knows no ticket t-9")
	l.run("T-3", "refused refused: the label after: names no ticket")
	l.intake = struct{ ports.Intake }{l.queue} // such as an external program
	l.run("T-1", "refused refused: T-1 has the label after:t-2, but the intake of this route cannot look up a ticket")
	l.plans(0)
	l.tickets["T-1"].Labels = nil
	l.run("T-1", started)

	l.intake, l.down, l.asked = l.queue, 9, 0 // an outage is no answer of the tracker
	l.cfg.Limits = map[string]float64{"repair_rounds": 0}
	l.tickets["T-1"].Labels = []string{"after:t-2"}
	l.run("T-1", "failed cannot look up t-2, which the label after:t-2 names: the tracker does not answer")
}

func TestAfterIsOffByDefault(t *testing.T) {
	for _, features := range []map[string]config.Feature{nil, {"after_labels": {}}} {
		l := newLine(t, map[string]string{"T-1": "after:t-1 after:t-9"})
		l.cfg.Features = features
		l.run("T-1", started)
		if l.plans(1); l.asked != 0 {
			t.Error("the tracker was asked")
		}
	}
}

func TestAfterAnswerIsRecordedOnceAndAskedAgain(t *testing.T) {
	const wait = "waiting waits for T-2"
	want := func(l *line, ends ...string) {
		t.Helper()
		if got := l.ends(); got != strings.Join(ends, "; ") {
			t.Errorf("the log says %q, want %q", got, ends)
		}
	}
	l := newLine(t, map[string]string{"T-1": "", "T-2": ""})
	l.run("T-1", started) // a plan that a person was asked about
	l.tickets["T-1"].Labels = []string{"after:t-2"}
	for range 3 {
		l.run("T-1", wait)
	}
	if l.asked != 3 {
		t.Errorf("the tracker was asked %d times", l.asked)
	}
	want(l, "job.waiting a person decides", "job.waiting waits for T-2")

	// An answer to the plan changes what results shows, so the wait is said once more.
	if _, err := l.log().Append("ann", "approval.answer", "T-1", map[string]any{"approve": true}); err != nil {
		t.Fatal(err)
	}
	l.run("T-1", wait)
	l.run("T-1", wait)
	want(l, "job.waiting a person decides", "job.waiting waits for T-2", "job.waiting waits for T-2")

	// The plan is the one from before, and the question about it is news again, also with the switch off.
	l.cfg.Features = nil
	l.run("T-1", started)
	l.run("T-1", started)
	l.plans(1)
	want(l, "job.waiting a person decides", "job.waiting waits for T-2", "job.waiting waits for T-2", "job.waiting a person decides")

	l = newLine(t, map[string]string{"T-1": "after:t-1"})
	l.run("T-1", "refused refused: T-1 has the label after:t-1, so it would wait for itself")
	l.run("T-1", "refused refused: T-1 has the label after:t-1, so it would wait for itself")
	want(l, "job.refused refused: T-1 has the label after:t-1, so it would wait for itself")
}
