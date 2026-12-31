package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/order"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// crew is a factory with many tickets. Its writer changes every file of the plan, and its forge is a repo on disk.
type crew struct {
	ports.Intake
	ports.Planner
	ports.Forge
	ports.Models
	t         *testing.T
	dir, repo string
	log       *audit.Log
	cfg       *config.Config
	off       bool

	files, labels map[string]string // by ticket, separated by blanks
	writes        func(key string)  // runs while the writer of the ticket works
	broken        map[string]bool   // whose writer fails

	mu    sync.Mutex
	plans map[string]int
	wrote []string
	state map[string]string // of the requests, by ticket
}

func newCrew(t *testing.T, files map[string]string) *crew {
	t.Helper()
	p := &plant{}
	p.start(t)
	p.cfg.Limits = map[string]float64{"repair_rounds": 0}
	return &crew{t: t, dir: p.dir, repo: p.repo, log: p.log, cfg: p.cfg, files: files, labels: map[string]string{},
		broken: map[string]bool{}, plans: map[string]int{}, state: map[string]string{}}
}

func (c *crew) Ticket(_ context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: i.Identifier, Title: "one", Author: "ann", URL: "file:1", Labels: strings.Fields(c.labels[i.Identifier])}, nil, nil
}

func (c *crew) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.plans[in.Ticket.Key]++
	return contract.Plan{Scope: fmt.Sprint("version ", c.plans[in.Ticket.Key]), RiskClass: "code", ExpectedResult: "r",
		Changes:          []contract.Change{{Repo: "a/app", Files: strings.Fields(c.files[in.Ticket.Key])}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "true"}}}, contract.Usage{Measured: true}, nil
}

func (*crew) Worker(string) (ports.Worker, error)          { return ports.Worker{Image: "i"}, nil }
func (c *crew) Remote(string) (string, []string, []string) { return c.repo, nil, nil }
func (*crew) Base(context.Context, string) (string, error) { return "main", nil }
func (*crew) request(key string) ports.Request {
	return ports.Request{ID: key, URL: "https://forge.example/" + key}
}
func (*crew) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	return []contract.Evidence{{Name: "c", Result: "passed"}}, contract.Usage{}, nil
}

func (c *crew) Find(_ context.Context, _, _, branch string) (ports.Request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key := strings.TrimPrefix(branch, "proofmill/"); c.state[key] != "" {
		return c.request(key), nil
	}
	return ports.Request{}, ports.ErrNotFound
}

func (c *crew) Open(_ context.Context, in ports.OpenIn) (ports.Request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.TrimPrefix(in.Branch, "proofmill/")
	c.state[key] = "open"
	return c.request(key), nil
}

func (c *crew) State(_ context.Context, _, key string) (ports.RequestState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	head, err := exec.Command("git", "-C", c.repo, "rev-parse", "refs/heads/proofmill/"+key).Output()
	return ports.RequestState{State: c.state[key], Head: strings.TrimSpace(string(head)), CI: "passed"}, err
}

// hand is the sandbox of the writer.
type hand struct {
	ports.Sandbox
	*crew
}

func (h hand) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	h.mu.Lock()
	h.wrote = append(h.wrote, r.Ticket.Key)
	h.mu.Unlock()
	if h.writes != nil {
		h.writes(r.Ticket.Key)
	}
	if h.broken[r.Ticket.Key] {
		return ports.Outcome{}, errors.New("the writer broke")
	}
	err := os.CopyFS(r.Result, os.DirFS(r.Source))
	for _, f := range r.Plan.Changes[0].Files {
		err = errors.Join(err, os.WriteFile(filepath.Join(r.Result, f), []byte(r.Ticket.Key+"\n"), 0o644))
	}
	return ports.Outcome{Usage: contract.Usage{Measured: true}}, err
}

// run is one look at a ticket, as after a restart. It returns the state and the reason.
func (c *crew) run(key string) string {
	c.t.Helper()
	book, err := ledger.Open(filepath.Join(c.dir, "route"))
	if err != nil {
		c.t.Error(err)
		return ""
	}
	r := &Router{cfg: c.cfg, log: c.log, actor: "test", Intake: c, planner: c, gates: yes{}, forge: c, ledger: book, models: c,
		writer: hand{crew: c}, checks: []ports.Check{c}, data: c.dir, Trace: c.dir}
	r.route.To.Repos, r.route.Orchestrate = []string{"a/app"}, !c.off
	r.Do(c.t.Context(), domain.Issue{Identifier: key})
	got := r.Results()[0]
	return strings.TrimSpace(got.State + " " + got.Reason)
}

func (c *crew) want(key, want string) {
	c.t.Helper()
	if got := c.run(key); got != want && !(want == "failed" && strings.HasPrefix(got, want)) {
		c.t.Errorf("%s: %q, wanted %q", key, got, want)
	}
}

// ends is what the forge says about the request of a ticket from now on, and what a look at it writes down.
func (c *crew) ends(key, state string) {
	c.t.Helper()
	c.mu.Lock()
	c.state[key] = state
	c.mu.Unlock()
	d := map[string]any{"repo": "a/app", "url": c.request(key).URL, "state": state}
	if state == "merged" {
		d["merged_at"] = time.Now().UTC()
	}
	if _, err := c.log.Append("test", "request.state", key, d); err != nil {
		c.t.Fatal(err)
	}
}

func (c *crew) planned(key string, want int) {
	c.t.Helper()
	if c.plans[key] != want {
		c.t.Errorf("%s has %d plans, wanted %d", key, c.plans[key], want)
	}
}

// actions returns what the log says about a ticket.
func (c *crew) actions(key string) (out []string) {
	c.t.Helper()
	recs, err := c.log.Records()
	if err != nil {
		c.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Job == key {
			out = append(out, r.Action)
		}
	}
	return out
}

func (c *crew) size() int {
	recs, err := c.log.Records()
	if err != nil {
		c.t.Fatal(err)
	}
	return len(recs)
}

const behind1 = "waiting waits for T-1: both change x.go (orchestrate)"

func TestOrchestrateSameCodeFileOneAfterTheOther(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go"})
	c.cfg.Features["scheduler"] = shares("x.go") // the order counts code on this list too
	c.writes = func(key string) {
		if key == "T-1" {
			c.want("T-2", behind1)
		}
	}
	c.want("T-1", "opened")
	before := c.size()
	c.want("T-2", behind1) // the request is still open
	c.want("T-2", behind1)
	if after := c.size(); after != before {
		t.Errorf("a ticket that still waits wrote %d records", after-before)
	}
	if got := strings.Join(c.actions("T-2"), " "); strings.Contains(got, "gate.plan") || !strings.HasSuffix(got, "job.waiting") {
		t.Errorf("the log says %s", got)
	}
	c.ends("T-1", "merged")
	c.want("T-2", "opened")
	if !slices.Equal(c.wrote, []string{"T-1", "T-2"}) {
		t.Errorf("the writers of %v ran", c.wrote)
	}
	if n := strings.Count(strings.Join(c.actions("T-2"), " "), "gate.plan"); n != 1 {
		t.Errorf("%d starts in the log", n)
	}
}

// All of them ask at once, and all change the same file. The question and the answer in the log are one step.
func TestOrchestrateAsksOneAtATime(t *testing.T) {
	c := newCrew(t, map[string]string{})
	var wg sync.WaitGroup
	for n := range 8 {
		c.files[fmt.Sprint("T-", n)] = "x.go"
	}
	for key := range c.files {
		wg.Go(func() { c.run(key) })
	}
	wg.Wait()
	for key := range c.files { // the one that goes first may have asked before the others had a plan, or after
		if len(c.wrote) == 0 {
			c.run(key)
		}
	}
	if len(c.wrote) != 1 {
		t.Errorf("the writers of %v ran", c.wrote)
	}
}

func TestOrchestrateNothingSharedSideBySide(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go NOTES.md", "T-2": "y.go NOTES.md"}) // a document holds nobody
	c.writes = func(key string) {
		if key == "T-1" {
			c.want("T-2", "opened")
		}
	}
	c.want("T-1", "opened")
	if !slices.Equal(c.wrote, []string{"T-1", "T-2"}) {
		t.Errorf("the writers of %v ran", c.wrote)
	}
}

func TestOrchestratePlansAgainAfterMergeOfItsFiles(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go"})
	c.want("T-1", "opened")
	c.want("T-2", behind1)
	c.planned("T-2", 1)
	c.ends("T-1", "merged")
	c.files["T-2"] = "c.go" // what the planner finds in the new code
	c.want("T-2", "opened")
	c.planned("T-2", 2)
	if got := c.actions("T-2"); !slices.Contains(got, "replan") {
		t.Errorf("the log says %v", got)
	}
	recs, err := c.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		var d struct{ Files []string }
		if r.Job == "T-2" && r.Action == "round" && (json.Unmarshal(r.Detail, &d) != nil || !slices.Equal(d.Files, []string{"c.go"})) {
			t.Errorf("the change has %s", r.Detail)
		}
	}
}

// The new plan has files that another ticket changes now, so it waits again, with that plan.
func TestOrchestrateANewPlanMayWaitToo(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go", "T-2": "x.go b.go", "T-3": "z.go"})
	c.want("T-1", "opened")
	c.want("T-3", "opened")
	c.want("T-2", behind1)
	c.ends("T-1", "merged")
	c.files["T-2"] = "z.go"
	for range 2 {
		c.want("T-2", "waiting waits for T-3: both change z.go (orchestrate)")
	}
	c.planned("T-2", 2)
}

func TestOrchestrateKeepsPlanAfterOtherMerge(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go", "T-3": "z.go"})
	c.want("T-1", "opened")
	c.want("T-2", behind1)
	c.want("T-3", "opened")
	c.ends("T-3", "merged")
	c.want("T-2", behind1)
	c.ends("T-1", "closed")
	c.want("T-2", "opened")
	c.planned("T-2", 1)
	if got := c.actions("T-2"); slices.Contains(got, "replan") {
		t.Errorf("the log says %v", got)
	}
}

func TestOrchestrateGoesAheadWhenTheFirstStopped(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go"})
	c.broken["T-1"] = true
	c.writes = func(key string) {
		if key == "T-1" {
			c.want("T-2", behind1)
		}
	}
	c.want("T-1", "failed")
	c.want("T-2", "opened")
	c.planned("T-2", 1)

	c = newCrew(t, map[string]string{"T-1": "x.go a.go", "T-2": "x.go b.go"})
	c.want("T-1", "opened")
	c.want("T-2", behind1)
	c.ends("T-1", "closed")
	c.want("T-2", "opened")
}

func TestOrchestrateAfterLabelKeepsWaiting(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go", "T-2": "y.go", "T-3": "x.go c.go"})
	c.labels["T-2"] = "after:t-1"
	c.broken["T-1"] = true
	c.want("T-1", "failed")
	const failed = "waiting waits for T-1: label after:t-1, which failed, and only its merge ends this, so a person has to look (orchestrate)"
	c.want("T-2", failed)
	c.want("T-2", failed)
	c.want("T-3", "opened") // control: it only shares a file
	c.ends("T-3", "closed")

	delete(c.broken, "T-1")
	c.want("T-1", "opened")
	c.want("T-2", "waiting waits for T-1: label after:t-1 (orchestrate)")
	c.ends("T-1", "merged")
	c.want("T-2", "opened")

	c = newCrew(t, map[string]string{"T-2": "y.go"})
	c.labels["T-2"] = "after:T-1"
	c.want("T-2", "waiting waits for T-1: label after:T-1, unknown: the log has no such ticket, so a person has to look (orchestrate)")
	c.labels["T-2"] = "" // the log still has the old labels
	c.want("T-2", "opened")
}

func TestOrchestrateWithdrawnTicketHoldsNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // for its clock
		c := newCrew(t, map[string]string{"T-1": "x.go", "T-2": "x.go b.go", "T-3": "x.go"})
		c.want("T-3", "opened")
		c.want("T-1", "waiting waits for T-3: both change x.go (orchestrate)")
		time.Sleep(time.Hour)
		c.ends("T-3", "merged")
		c.want("T-2", behind1) // T-1 goes first, but nobody offers it any more
		time.Sleep(order.Patience)
		c.want("T-2", "opened")
	})
}

func TestOrchestrateOffChangesNothing(t *testing.T) {
	c := newCrew(t, map[string]string{"T-1": "x.go", "T-2": "x.go", "T-3": "x.go"})
	c.off = true
	c.labels["T-2"] = "after:T-9"
	c.writes = func(key string) {
		if key == "T-1" {
			c.want("T-2", "opened") // without a scheduler nothing keeps them apart
			c.ends("T-2", "merged")
		}
	}
	c.want("T-1", "opened")
	c.want("T-3", "opened")
	want := []string{"gate.start", "plan", "gate.plan", "round", "ci", "job.opened"}
	for _, key := range []string{"T-1", "T-3"} {
		got := slices.DeleteFunc(c.actions(key), func(a string) bool { return !slices.Contains(want, a) && a != "replan" && a != "job.waiting" })
		if !slices.Equal(slices.Compact(got), slices.Compact(want)) {
			t.Errorf("the log says %v about %s", got, key)
		}
		c.planned(key, 1)
	}
	// The switch makes no new work out of a finished ticket.
	before := c.size()
	c.off = false
	c.want("T-1", "opened done before: opened")
	if c.planned("T-1", 1); c.size() != before {
		t.Error("a finished ticket is work again")
	}
}
