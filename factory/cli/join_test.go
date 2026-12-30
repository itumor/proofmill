package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/agent/factoryjob"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/orchestrator"
	"github.com/itumor/proofmill/internal/registry"
	"github.com/itumor/proofmill/internal/storage/sqlite"
	"github.com/itumor/proofmill/internal/tracker/file"
	"github.com/itumor/proofmill/internal/waittest"
	flows "github.com/itumor/proofmill/internal/workflow"
)

func init() {
	ports.Register("plan", "desk", func(ports.Env) (ports.Planner, error) { return theDesk, nil })
}

// theDesk is the desk of the test that runs now.
var theDesk *desk

// desk is a planner that keeps each job until the test lets it go. Then the job fails, so its ticket
// stays in the queue.
type desk struct {
	t       *testing.T
	dir     string // of factory.yaml
	data    string
	started chan string // the key of each job that begins to work

	mu      sync.Mutex
	doors   map[string]chan struct{}
	working int
	most    int
}

func (d *desk) door(key string) chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.doors[key] == nil {
		d.doors[key] = make(chan struct{})
	}
	return d.doors[key]
}

func (d *desk) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	d.mu.Lock()
	d.working++
	d.most = max(d.most, d.working)
	d.mu.Unlock()
	d.started <- in.Ticket.Key
	select {
	case <-d.door(in.Ticket.Key):
	case <-ctx.Done():
	}
	d.mu.Lock()
	d.working--
	d.mu.Unlock()
	return contract.Plan{}, contract.Usage{}, ports.Final(errors.New("the test wants no plan"))
}

// free lets the job of a ticket go, now and in every later round.
func (d *desk) free(key string) { close(d.door(key)) }

func (d *desk) ticket(folder, key string) {
	d.t.Helper()
	part := filepath.Join(d.dir, folder, "."+key)
	if err := os.WriteFile(part, fmt.Appendf(nil, "{key: %s, title: t, author: ann}", key), 0o600); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Rename(part, filepath.Join(d.dir, folder, key+".yaml")); err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) starts(key, when string) {
	d.t.Helper()
	if got := waittest.Receive(d.t, d.started, "the start of "+key+" "+when); got != key {
		d.t.Fatalf("%s started %s, want %s", got, when, key)
	}
}

// nothing starts for the time of many looks.
func (d *desk) nothing(when string) {
	d.t.Helper()
	waittest.Never(d.t, d.started, 30*tick, "a start "+when)
}

const (
	tick  = 10 * time.Millisecond
	works = sound + "  plan: { on: true, provider: desk }\n"
	other = `  - from: { connection: more }
    to: { connection: forge, repos: [a/three] }
    pack: [go]
`
)

func newDesk(t *testing.T, text string) *desk {
	t.Helper()
	oldGlance, oldMost := glance, most
	glance, most = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { glance, most = oldGlance, oldMost })
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/pulls/") {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, `{"default_branch":"main","permissions":{"push":true}}`)
	}))
	t.Cleanup(forge.Close)
	settings := configured(t, strings.Replace(text, "http://127.0.0.1:1", forge.URL, 1))
	d := &desk{t: t, dir: filepath.Dir(settings), data: t.TempDir(), started: make(chan string, 100), doors: map[string]chan struct{}{}}
	os.Mkdir(filepath.Join(d.dir, "more"), 0o700)
	theDesk = d
	return d
}

func (d *desk) load() (*config.Config, error) {
	return config.Load(filepath.Join(d.dir, "factory.yaml"), config.ChangesFile(d.data))
}

// begin starts run, with or without --watch, and returns its end.
func (d *desk) begin(watch bool) (over <-chan error) {
	d.t.Helper()
	c, err := d.load()
	if err != nil {
		d.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done, gone := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(gone)
		if watch {
			done <- keep(ctx, c, d.load, d.data, audit.File(d.data), "test", "operator", d.engine, tick)
		} else {
			done <- jobs(ctx, c, d.load, d.data, audit.File(d.data), "test", "operator", d.engine)
		}
	}()
	d.t.Cleanup(func() {
		cancel()
		waittest.Receive(d.t, gone, "the end of the factory")
	})
	return done
}

// engine is the real orchestrator, as cmd/sortie starts it with --once. Only its looks come sooner.
func (d *desk) engine(ctx context.Context, args []string, _, _ io.Writer) int {
	err := func() error {
		flow := args[len(args)-1]
		b, err := os.ReadFile(flow)
		if err != nil {
			return err
		}
		text := strings.Replace(string(b), `"interval_ms": 10000`, fmt.Sprintf(`"interval_ms": %d`, tick.Milliseconds()), 1)
		if text == string(b) {
			return errors.New("the orchestrator's config has another form")
		}
		if err := os.WriteFile(flow, []byte(text), 0o600); err != nil {
			return err
		}
		log := slog.New(slog.DiscardHandler)
		m, err := flows.NewManager(flow, log)
		if err != nil {
			return err
		}
		c := m.Config()
		tracker, err := file.NewFileAdapter(map[string]any{"path": filepath.Join(filepath.Dir(flow), "issues.json"),
			"active_states": c.Tracker.ActiveStates, "handoff_state": c.Tracker.HandoffState})
		if err != nil {
			return err
		}
		agent, err := factoryjob.New()
		if err != nil {
			return err
		}
		store, err := sqlite.Open(ctx, c.DBPath)
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.Migrate(ctx); err != nil {
			return err
		}
		orchestrator.NewOrchestrator(orchestrator.OrchestratorParams{
			State:  orchestrator.NewState(c.Polling.IntervalMS, c.Agent.MaxConcurrentAgents, 0, nil, orchestrator.AgentTotals{}),
			Logger: log, TrackerAdapter: tracker, TrackerKind: "file", AgentAdapter: agent, WorkflowManager: m, Store: store, Once: true,
			AgentAdapterByKind: func(string) (domain.AgentAdapter, error) { return agent, nil },
			PreflightParams: orchestrator.PreflightParams{ReloadWorkflow: m.Reload, ConfigFunc: m.Config,
				TrackerRegistry: registry.Trackers, AgentRegistry: registry.Agents},
		}).Run(ctx)
		return nil
	}()
	if err != nil && ctx.Err() == nil {
		d.t.Error("the orchestrator:", err)
		return 1
	}
	return 0
}

func TestANewTicketJoinsTheRound(t *testing.T) {
	d := newDesk(t, works)
	d.ticket("tickets", "A")
	d.begin(true)
	d.starts("A", "first")
	d.ticket("tickets", "B")
	d.starts("B", "while A works")
	d.free("B")
	d.ticket("tickets", "C") // the only project takes new tickets as long as something works
	d.starts("C", "while A still works")
}

func TestATicketRunsOnceInARound(t *testing.T) {
	d := newDesk(t, works)
	d.ticket("tickets", "A")
	d.ticket("tickets", "B")
	d.begin(true)
	for range 2 {
		waittest.Receive(t, d.started, "a start of the first round")
	}
	d.free("A")
	d.ticket("tickets", "C")
	d.starts("C", "while B works")
	d.free("C")
	d.nothing("of a ticket that ran in this round")
	d.free("B")
	for seen := map[string]bool{}; len(seen) < 3; { // control: all three are still in the queue
		seen[waittest.Receive(t, d.started, "a start of a later round")] = true
	}
}

func TestNewTicketsKeepToParallel(t *testing.T) {
	d := newDesk(t, works+"limits: { parallel: 2 }\n")
	d.ticket("tickets", "A")
	d.begin(true)
	d.starts("A", "first")
	for _, key := range []string{"B", "C", "D"} {
		d.ticket("tickets", key)
	}
	seen := map[string]bool{}
	for len(seen) < 3 {
		key := waittest.Receive(t, d.started, "the start of a new ticket")
		if seen[key] || key == "A" {
			t.Fatal(key, "started a second time")
		}
		seen[key] = true
		if len(seen) == 1 {
			d.nothing("while both places are taken")
		}
		d.free(key)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.most != 2 {
		t.Error(d.most, "jobs worked at the same time, want 2")
	}
}

func TestAStopKeepsANewTicketOut(t *testing.T) {
	d := newDesk(t, works)
	d.ticket("tickets", "A")
	d.begin(true)
	d.starts("A", "first")
	log, err := audit.Open(audit.File(d.data))
	if err != nil {
		t.Fatal(err)
	}
	if err := control.Halt(log, d.data, "otto", false); err != nil {
		t.Fatal(err)
	}
	d.ticket("tickets", "B")
	d.nothing("after the stop, while A works")
	d.free("A")
	d.nothing("after the stop and the end of A")
	d.free("B")
	if err := control.Release(log, d.data, "otto"); err != nil {
		t.Fatal(err)
	}
	for waittest.Receive(t, d.started, "the start of B after the stop is over") != "B" {
	}
}

func TestARunWithoutWatchLeavesANewTicket(t *testing.T) {
	d := newDesk(t, works)
	d.ticket("tickets", "A")
	over := d.begin(false)
	d.starts("A", "first")
	d.ticket("tickets", "B")
	d.nothing("in a run without --watch")
	d.free("A")
	if err := waittest.Receive(t, over, "the end of the run"); err == nil || !strings.Contains(err.Error(), "1 of 1 runs") {
		t.Error(err)
	}
	d.nothing("after the run")
	d.free("B")
	d.begin(false)
	for waittest.Receive(t, d.started, "the start of B in the next run") != "B" {
	}
}

func TestTheNextProjectGetsItsTurn(t *testing.T) {
	text := strings.Replace(works, "features:\n", other+"features:\n", 1)
	text = strings.Replace(text, "routes:\n", "  more: { type: file, path: ./more }\nroutes:\n", 1)
	d := newDesk(t, text)
	d.ticket("tickets", "A")
	d.ticket("more", "Z")
	d.begin(true)
	d.starts("A", "first")
	d.ticket("tickets", "B")
	d.starts("B", "while A works")
	d.free("A")
	// The end of A reaches the orchestrator a moment later, and until then a new ticket may join.
	waittest.Until(t, func() error {
		recs, err := audit.Read(audit.File(d.data))
		if err != nil {
			return err
		}
		for _, r := range recs {
			if r.Action == "job.failed" && r.Job == "A" {
				return nil
			}
		}
		return errors.New("the job of A has no end yet")
	})
	d.nothing("before the new ticket")
	d.ticket("tickets", "C")
	d.nothing("of the first project after its first look is done")
	d.free("B")
	d.starts("Z", "when the last job of the first project has ended")
}

// The looks keep to --every, and none is made when no job could start.
func TestWhenARoundLooksAgain(t *testing.T) {
	now, _, _ := under(t, sound)
	var no error
	g := &gate{may: func() error { return no }}
	now.every = time.Hour
	if joins(now, g, nil, false)(true) {
		t.Error("it looks before --every is over")
	}
	now.every = 0
	if look := joins(now, g, nil, false); !look(true) || !look(false) {
		t.Error("the only project does not look while a job works")
	}
	if look := joins(now, g, nil, true); !look(true) || look(false) {
		t.Error("one of several projects looks for as long as its first tickets work, and no longer")
	}
	no = errSwitched
	if joins(now, g, nil, false)(true) {
		t.Error("it looks although no job may start")
	}
	no = nil
	if _, err := now.log.Append("test", "usage", "T-1", map[string]any{"usage": map[string]any{"usd": 20, "measured": true}}); err != nil {
		t.Fatal(err)
	}
	if joins(now, g, nil, false)(true) {
		t.Error("it looks although the money of the day is used up")
	}
}
