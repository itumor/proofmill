package router

import (
	"context"
	"errors"
	"fmt"
	"os"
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

type tickets struct {
	ports.Intake
	title  string
	labels []string
}

func (i *tickets) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: "T-1", Title: i.title, Author: "ann", URL: "file:1", Labels: i.labels}, nil, nil
}

// moody writes another plan every time, like a model.
type moody struct{ calls int }

func (m *moody) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	m.calls++
	return contract.Plan{Scope: fmt.Sprint("version ", m.calls), RiskClass: "code", ExpectedResult: "r",
		Changes:          []contract.Change{{Repo: "a/app", Files: []string{"x"}}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "test -s x"}}}, contract.Usage{InputTokens: 5, Measured: true}, nil
}

type person struct {
	ports.Gates
	yes  bool
	seen []string
}

func (p *person) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }
func (p *person) Approved(_ context.Context, _ contract.Ticket, plan contract.Plan) (ports.Decision, error) {
	p.seen = append(p.seen, plan.Scope)
	return ports.Decision{Allow: p.yes, Wait: !p.yes, Reason: "a person decides"}, nil
}

type noForge struct{ ports.Forge }

func (noForge) Remote(repo string) (string, []string, []string) { return repo, nil, nil }

func (noForge) Base(context.Context, string) (string, error) {
	return "", ports.Final(errors.New("reached the forge")) // no try is taken
}

// An approval counts for exactly one plan, so a waiting ticket must keep its plan.
func TestAWaitingTicketKeepsItsPlan(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "route")
	file := filepath.Join(filepath.Dir(dir), "audit.jsonl")
	log, err := audit.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	book, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	in, planner, gate := &tickets{title: "one"}, &moody{}, &person{}
	r := &Router{cfg: &config.Config{}, log: log, actor: "test", Intake: in, planner: planner, gates: gate, forge: noForge{}, ledger: book}
	r.route.To.Repos = []string{"a/app"}
	do := func(want string) {
		t.Helper()
		r.Do(context.Background(), domain.Issue{Identifier: "1"})
		all := r.Results()
		if last := all[len(all)-1]; last.State+" "+last.Reason != want {
			t.Errorf("got %q %q, want %q", last.State, last.Reason, want)
		}
	}
	do("waiting a person decides")
	first, _ := os.ReadFile(file)
	do("waiting a person decides")
	do("waiting a person decides")
	if again, _ := os.ReadFile(file); len(again) != len(first) {
		t.Errorf("a ticket that still waits wrote to the audit log: %s", again[len(first):])
	}
	gate.yes = true
	do("failed reached the forge")
	do("failed reached the forge") // a failure must not ask the person again
	if planner.calls != 1 || strings.Join(gate.seen, ",") != "version 1,version 1,version 1,version 1,version 1" {
		t.Errorf("%d plans, the person saw %v", planner.calls, gate.seen)
	}
	// Neither a label nor a limit is part of what the person approved.
	in.labels = []string{"urgent"}
	do("failed reached the forge")
	r.cfg.Limits = map[string]float64{"usd_per_day": 50}
	do("failed reached the forge")
	if planner.calls != 1 {
		t.Errorf("a label or a limit cost the approval: %d plans", planner.calls)
	}
	in.title, gate.yes = "two", false // control: another ticket text needs another plan
	do("waiting a person decides")
	if planner.calls != 2 || gate.seen[len(gate.seen)-1] != "version 2" {
		t.Errorf("%d plans, the person saw %v", planner.calls, gate.seen)
	}
}

// desk is a router whose planner costs money each time. It stands for one run of the factory after
// another: only the ledger and the audit log live on.
type desk struct {
	t       *testing.T
	dir     string
	in      *tickets
	planner *moody
	gate    ports.Gates
	cfg     *config.Config
}

func newDesk(t *testing.T, gate ports.Gates) *desk {
	return &desk{t, filepath.Join(t.TempDir(), "route"), &tickets{title: "one"}, &moody{}, gate, &config.Config{}}
}

func (d *desk) run(ctx context.Context) string {
	d.t.Helper()
	log, err := audit.Open(filepath.Join(filepath.Dir(d.dir), "audit.jsonl"))
	if err != nil {
		d.t.Fatal(err)
	}
	book, err := ledger.Open(d.dir)
	if err != nil {
		d.t.Fatal(err)
	}
	r := &Router{cfg: d.cfg, log: log, actor: "test", Intake: d.in, planner: d.planner, gates: d.gate, forge: noForge{}, ledger: book}
	r.route.To.Repos = []string{"a/app"}
	r.Do(ctx, domain.Issue{Identifier: "1"})
	last := r.Results()[0]
	return last.State + " " + last.Reason
}

// Trackers put labels on a ticket, and people raise limits. Neither changes what the person
// approved, so the plan stays, and nobody pays for a new one.
func TestALabelOrALimitKeepsThePlan(t *testing.T) {
	gate := &person{}
	d := newDesk(t, gate)
	d.run(t.Context())
	d.in.labels = []string{"factory", "seen"}
	d.run(t.Context())
	d.cfg = &config.Config{Limits: map[string]float64{"open_requests": 20}}
	gate.yes = true
	if got := d.run(t.Context()); got != "failed reached the forge" || d.planner.calls != 1 {
		t.Errorf("%q after %d plans; the person saw %v", got, d.planner.calls, gate.seen)
	}
	d.in.title = "two" // control
	if d.run(t.Context()); d.planner.calls != 2 {
		t.Error("another text needs another plan")
	}
}

type strict struct {
	ports.Gates
	why string
}

func (s *strict) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }
func (s *strict) Approved(context.Context, contract.Ticket, contract.Plan) (ports.Decision, error) {
	return ports.Decision{Allow: s.why == "", Reason: s.why}, nil
}

// The policy is a file of its own. When it gets less strict, the ticket goes on. While it is the
// same, the refusal costs nothing and is one record.
func TestARefusalOfThePolicyIsAskedAgain(t *testing.T) {
	gate := &strict{why: "nobody may approve this"}
	d := newDesk(t, gate)
	d.run(t.Context())
	file := filepath.Join(filepath.Dir(d.dir), "audit.jsonl")
	first, _ := os.ReadFile(file)
	if got := d.run(t.Context()); got != "refused nobody may approve this" {
		t.Error(got)
	}
	if again, _ := os.ReadFile(file); len(again) != len(first) {
		t.Errorf("the same refusal is a new record: %s", again[len(first):])
	}
	gate.why = ""
	if got := d.run(t.Context()); got != "failed reached the forge" || d.planner.calls != 1 {
		t.Errorf("%q after %d plans", got, d.planner.calls)
	}
}

// power goes out while the question is on its way to the person: the audit log has it already.
type power struct {
	person
	out func()
}

func (p *power) Approved(ctx context.Context, t contract.Ticket, plan contract.Plan) (ports.Decision, error) {
	d, err := p.person.Approved(ctx, t, plan)
	if p.out != nil {
		p.out()
		return d, context.Canceled
	}
	return d, err
}

func TestAStopWhileAskingKeepsThePlan(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	gate := &power{out: stop}
	d := newDesk(t, gate)
	d.run(ctx)
	gate.out, gate.yes = nil, true
	d.run(t.Context())
	if d.planner.calls != 1 || strings.Join(gate.seen, ",") != "version 1,version 1" {
		t.Errorf("%d plans, the person saw %v", d.planner.calls, gate.seen)
	}
}

// answered has a request for every branch.
type answered struct {
	noForge
	asked int
}

func (*answered) Base(context.Context, string) (string, error) { return "main", nil }
func (f *answered) Find(context.Context, string, string, string) (ports.Request, error) {
	f.asked++
	return ports.Request{ID: "1", URL: "http://forge/1"}, nil
}

// A lost data folder, or a finished ticket that somebody puts back: nobody shall pay for a plan or
// approve one that is never built.
func TestATicketWithARequestIsNotPlannedAgain(t *testing.T) {
	config.Built["request"] = append(config.Built["request"], "builtin")
	t.Cleanup(func() { config.Built["request"] = config.Built["request"][:len(config.Built["request"])-1] })
	for _, repos := range [][]string{{"a/app"}, {"a/app", "a/web"}} {
		dir := filepath.Join(t.TempDir(), "route")
		log, err := audit.Open(filepath.Join(filepath.Dir(dir), "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		book, err := ledger.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		planner, f := &moody{}, &answered{}
		r := &Router{cfg: &config.Config{}, log: log, actor: "test", Intake: &tickets{title: "one"}, planner: planner, gates: &person{}, forge: f, ledger: book}
		r.route.To.Repos = repos
		r.Do(context.Background(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "exists" || len(got.Requests) != len(repos) || planner.calls != 0 {
			t.Errorf("%+v after %d plans", got, planner.calls)
		}
	}
}
