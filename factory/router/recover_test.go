package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/fulldisk"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

func TestMain(m *testing.M) {
	recoverWait, ciPoll, ciBegin, ciEnd = time.Millisecond, time.Millisecond, 10*time.Millisecond, 300*time.Millisecond
	m.Run()
}

// step fails the first n times.
type step struct {
	n, calls int
	err      error
}

func (s *step) do() error {
	if s.calls++; s.calls <= s.n {
		return s.err
	}
	return nil
}

// plant is a whole factory without a model or a container. Its forge is a bare repo on disk, and each
// part can fail.
type plant struct {
	ports.Intake
	ports.Planner
	ports.Forge
	ports.Models

	intake, plan, build, check, base, find, open, state step

	exit    int      // of a writer that fails, instead of an error
	writes  []string // what the writer leaves in x, one text for each run; the last one repeats
	class   string
	ci      []string // the CI of each new commit; the last one repeats
	refused string   // what the check says about each patch
	usd     float64  // of one run of the writer

	repo, dir string
	log       *audit.Log
	cfg       *config.Config
	gates     ports.Gates
	origin    *contract.Origin
	fed       []string // the feedback that the writer got
	heads     []string
	looked    int // for finished work
	opened    bool
	lost      bool // the forge opens the request, and only its answer does not arrive
	closed    bool
	scheduler ports.Scheduler
	kill      func() // runs in the middle of run number killAt of the writer
	killAt    int
	talk      func(context.Context) // what the writer leaves behind to look at
	newest    func() *config.Config
	sizes     []contract.Limits // what each run of the writer may use
	solves    bool              // the switch resolve_conflicts
	clash     func() bool       // whether the forge says that there is a conflict
	then      func()            // runs when the request is open
	target    string            // the branch that the request merges into, when the forge names it
}

func (p *plant) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: "T-1", Title: "one", Author: "ann", URL: "file:1", Origin: p.origin}, nil, p.intake.do()
}

func (p *plant) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	class := p.class
	if class == "" {
		class = "code"
	}
	return contract.Plan{Scope: "s", RiskClass: class, ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: []string{"x"}}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "test -s x"}}}, contract.Usage{Measured: true}, p.plan.do()
}

func (p *plant) Worker(string) (ports.Worker, error) { return ports.Worker{Image: "i"}, nil }
func (p *plant) Remote(string) (string, []string, []string) {
	return p.repo, nil, []string{"hush-hush"}
}
func (p *plant) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	if p.refused != "" {
		return []contract.Evidence{{Name: "c", Result: "failed", Summary: p.refused}}, contract.Usage{}, p.check.do()
	}
	return []contract.Evidence{{Name: "c", Result: "passed"}}, contract.Usage{}, p.check.do()
}

// Base fails from the second question on. The first one only looks for finished work and forgives.
func (p *plant) Base(context.Context, string) (string, error) {
	if p.looked++; p.looked == 1 {
		return "main", nil
	}
	return "main", p.base.do()
}

func (p *plant) Find(context.Context, string, string, string) (ports.Request, error) {
	if p.looked > 1 {
		if err := p.find.do(); err != nil {
			return ports.Request{}, err
		}
	}
	if !p.opened {
		return ports.Request{}, ports.ErrNotFound
	}
	return ports.Request{ID: "1", URL: "plant:1"}, nil
}

func (p *plant) Open(context.Context, ports.OpenIn) (ports.Request, error) {
	if p.opened {
		return ports.Request{}, errors.New("there is a request already")
	}
	err := p.open.do()
	p.opened = err == nil || p.lost
	if p.then != nil {
		p.then()
	}
	return ports.Request{ID: "1", URL: "plant:1"}, err
}

func (p *plant) head() string {
	out, _ := exec.Command("git", "-C", p.repo, "rev-parse", "refs/heads/proofmill/T-1").Output()
	return strings.TrimSpace(string(out))
}

func (p *plant) State(context.Context, string, string) (ports.RequestState, error) {
	if err := p.state.do(); err != nil {
		return ports.RequestState{}, err
	}
	head := p.head()
	if len(p.heads) == 0 || p.heads[len(p.heads)-1] != head {
		p.heads = append(p.heads, head)
	}
	s := ports.RequestState{State: "open", Head: head, CI: p.ci[min(len(p.heads), len(p.ci))-1], CILog: "log of the CI", Base: p.target, Conflict: p.clash != nil && p.clash()}
	if p.closed {
		s.State = "closed"
	}
	return s, nil
}

// builder is the sandbox of the writer. It has a type of its own, because Run is no method of plant.
type builder struct {
	ports.Sandbox
	*plant
}

func (b builder) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	b.fed, b.sizes = append(b.fed, r.Feedback), append(b.sizes, r.Limits)
	if b.talk != nil {
		b.talk(ctx)
	}
	used := contract.Usage{USD: b.usd, Measured: true}
	if len(b.fed) == b.killAt {
		b.kill()
		return ports.Outcome{Usage: used}, errors.New("killed")
	}
	if err := b.build.do(); err != nil {
		if b.exit != 0 {
			return ports.Outcome{ExitCode: b.exit, Usage: used}, nil
		}
		return ports.Outcome{Usage: used}, err
	}
	text := "new\n"
	if len(b.writes) > 0 {
		text = b.writes[min(b.build.calls, len(b.writes))-1]
	}
	src, _ := os.ReadFile(filepath.Join(r.Source, ".gitea/workflows/ci.yml"))
	if b, err := os.ReadFile(filepath.Join(r.Source, ".gitattributes")); err == nil {
		os.WriteFile(filepath.Join(r.Result, ".gitattributes"), b, 0o644)
	}
	return ports.Outcome{Usage: used}, errors.Join(os.MkdirAll(filepath.Join(r.Result, ".gitea/workflows"), 0o700),
		os.WriteFile(filepath.Join(r.Result, ".gitea/workflows/ci.yml"), src, 0o644), os.WriteFile(filepath.Join(r.Result, "x"), []byte(text), 0o644))
}

type yes struct{ ports.Gates }

func (yes) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }
func (yes) Approved(context.Context, contract.Ticket, contract.Plan) (ports.Decision, error) {
	return ports.Decision{Allow: true}, nil
}
func (yes) Opened(context.Context, ports.Opened) (ports.Decision, error) {
	return ports.Decision{}, nil
}

func (p *plant) start(t *testing.T) {
	t.Helper()
	p.dir = t.TempDir()
	src := filepath.Join(p.dir, "src")
	p.repo = filepath.Join(p.dir, "repo.git")
	if err := errors.Join(os.MkdirAll(filepath.Join(src, ".gitea/workflows"), 0o700), os.WriteFile(filepath.Join(src, ".gitea/workflows/ci.yml"), []byte("on: push\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main", src}, {"-C", src, "add", "-A"},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "-m", "one"}, {"clone", "-q", "--bare", src, p.repo}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	var err error
	if p.log, err = audit.Open(filepath.Join(p.dir, "audit.jsonl")); err != nil {
		t.Fatal(err)
	}
	if p.cfg == nil {
		p.cfg = &config.Config{}
	}
	p.cfg.Features = map[string]config.Feature{"request": {On: true}, "tests": {On: true}}
	if p.gates == nil {
		p.gates = yes{}
	}
	if len(p.ci) == 0 {
		p.ci = []string{"passed"}
	}
}

// run is one run of the factory. A second one finds what the first one left on disk.
func (p *plant) run(ctx context.Context, t *testing.T) Result {
	t.Helper()
	r := p.router(t)
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func (p *plant) router(t *testing.T) *Router {
	t.Helper()
	book, err := ledger.Open(filepath.Join(p.dir, "route"))
	if err != nil {
		t.Fatal(err)
	}
	r := &Router{cfg: p.cfg, log: p.log, actor: "test", Intake: p, planner: p, gates: p.gates, forge: p, ledger: book, models: p,
		writer: builder{plant: p}, checks: []ports.Check{p}, data: p.dir, Trace: p.dir, scheduler: p.scheduler, Newest: p.newest}
	r.route.To.Repos, r.route.ResolveConflicts = []string{"a/app"}, p.solves
	return r
}

type try struct {
	Step  string `json:"step"`
	Try   int    `json:"try"`
	Limit int    `json:"limit"`
	Cause string `json:"cause"`
}

func (p *plant) tries(t *testing.T) (out []try) {
	t.Helper()
	records, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Action == "recover" {
			var one try
			if err := json.Unmarshal(r.Detail, &one); err != nil {
				t.Fatal(err)
			}
			out = append(out, one)
		}
	}
	return out
}

// Each step: it fails twice and then works, it never works, and it works at once with recover 0.
func TestAStepIsTriedAgain(t *testing.T) {
	away := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	for name, c := range map[string]struct {
		step string
		of   func(*plant) *step
		err  error
		exit int
	}{
		"tracker away":              {"start", func(p *plant) *step { return &p.intake }, away, 0},
		"planner breaks":            {"plan", func(p *plant) *step { return &p.plan }, errors.New("the planner ended with exit code 1"), 0},
		"model asks to slow down":   {"plan", func(p *plant) *step { return &p.plan }, errors.New("the planner ended with exit code 1; its last call to the model failed: the model server answered with status 429: slow down"), 0},
		"rate limit of a forge":     {"build", func(p *plant) *step { return &p.base }, errors.New("GET /repos: 403 Forbidden API rate limit exceeded"), 0},
		"forge away":                {"build", func(p *plant) *step { return &p.base }, away, 0},
		"sandbox does not start":    {"build", func(p *plant) *step { return &p.build }, fmt.Errorf("%w: Docker is stopped", ports.ErrNotStarted), 0},
		"writer breaks":             {"build", func(p *plant) *step { return &p.build }, away, 1},
		"reviewer breaks":           {"checks", func(p *plant) *step { return &p.check }, errors.New("the reviewer ended with exit code 1"), 0},
		"forge away at the request": {"request", func(p *plant) *step { return &p.open }, away, 0},
		"forge away during the CI":  {"request", func(p *plant) *step { return &p.state }, errors.New("GET /pulls/1: 500 Internal Server Error"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &plant{exit: c.exit}
			*c.of(p) = step{n: 2, err: c.err}
			p.start(t)
			if r := p.run(t.Context(), t); r.State != "opened" {
				t.Fatalf("fails twice: %s: %s", r.State, r.Reason)
			}
			got := p.tries(t)
			if len(got) != 2 || got[0].Step != c.step || got[0].Try != 1 || got[1].Try != 2 || got[1].Limit != 3 || got[0].Cause == "" {
				t.Errorf("fails twice: records %+v", got)
			}

			p = &plant{exit: c.exit}
			s := c.of(p)
			*s = step{n: 1000, err: c.err}
			p.start(t)
			r := p.run(t.Context(), t)
			if r.State != "failed" || s.calls != 4 || !strings.HasSuffix(r.Reason, "(no try is left, 3 of 3 are used)") {
				t.Errorf("never works: %s: %s, %d calls", r.State, r.Reason, s.calls)
			}

			p = &plant{exit: c.exit, cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 0}}}
			s = c.of(p)
			*s = step{n: 1, err: c.err}
			p.start(t)
			if r := p.run(t.Context(), t); r.State != "failed" || s.calls != 1 || len(p.tries(t)) != 0 || strings.Contains(r.Reason, "no try is left") {
				t.Errorf("switched off: %s: %s, %d calls", r.State, r.Reason, s.calls)
			}
		})
	}
}

// What cannot pass is not tried again, although tries are left.
func TestWhatIsNeverTriedAgain(t *testing.T) {
	limit := &config.Config{Limits: map[string]float64{"usd_per_run": 1}}
	for name, c := range map[string]struct {
		of    func(*plant) *step
		err   error
		plant plant
		want  string // of the reason
	}{
		"login of the forge":   {of: func(p *plant) *step { return &p.base }, err: errors.New("GET /repos/a/app: 401 Unauthorized bad token"), want: "401"},
		"right of the token":   {of: func(p *plant) *step { return &p.open }, err: errors.New("POST /pulls: 403 Forbidden no right"), want: "403"},
		"login of git":         {of: func(p *plant) *step { return &p.find }, err: errors.New("git: exit status 128: fatal: unable to access 'x': The requested URL returned error: 403"), want: "403"},
		"key of the model":     {of: func(p *plant) *step { return &p.build }, err: errors.New("the worker ended with exit code 1; its last call to the model failed: the model server answered with status 401"), want: "401"},
		"login of tracker":     {of: func(p *plant) *step { return &p.intake }, err: errors.New("cannot read who wrote T-1: 401 Unauthorized"), want: "401"},
		"no such repo":         {of: func(p *plant) *step { return &p.base }, err: ports.ErrNotFound, want: "has no repo a/app"},
		"mistake in settings":  {of: func(p *plant) *step { return &p.plan }, err: ports.Final(errors.New("no model for role planner")), want: "no model"},
		"no such command":      {of: func(p *plant) *step { return &p.build }, err: errors.New("-"), plant: plant{exit: 127}, want: "127"},
		"somebody else pushed": {of: func(p *plant) *step { return &p.find }, err: errors.New("git: exit status 1: ! [rejected] proofmill/T-1 (fetch first)"), want: "rejected"},
		"limit of the proxy":   {of: func(p *plant) *step { return &p.build }, err: errors.New("stopped: the job reached its spending limit"), want: "spending limit"},
		"limit of the run":     {of: func(p *plant) *step { return &p.build }, err: errors.New("broke"), plant: plant{usd: 2, cfg: limit}, want: "usd_per_run"},
		"secret in the change": {of: func(p *plant) *step { return &step{calls: 1} }, plant: plant{writes: []string{"hush-hush\n"}},
			want: "credential of the router"},
		"refused by a person": {of: func(p *plant) *step { return &step{calls: 1} }, plant: plant{gates: &no{}}, want: "a person said no"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &c.plant
			s := c.of(p)
			if c.err != nil {
				*s = step{n: 1000, err: c.err}
			}
			p.start(t)
			r := p.run(t.Context(), t)
			if !r.Bad() || s.calls != 1 || len(p.fed) > 1 || len(p.tries(t)) != 0 || !strings.Contains(r.Reason, c.want) {
				t.Errorf("%s: %s, %d calls, %d runs of the writer, records %+v", r.State, r.Reason, s.calls, len(p.fed), p.tries(t))
			}
		})
	}
}

// The forge opened the request and its answer got lost. The next try must find it, not open a second.
func TestALostAnswerOpensNoSecondRequest(t *testing.T) {
	p := &plant{lost: true, open: step{n: 1, err: errors.New("EOF")}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" || p.open.calls != 1 || len(r.Requests) != 1 {
		t.Errorf("%s: %s, %d calls", r.State, r.Reason, p.open.calls)
	}
}

type no struct{ yes }

func (no) Approved(context.Context, contract.Ticket, contract.Plan) (ports.Decision, error) {
	return ports.Decision{Reason: "a person said no"}, nil
}

// Every try counts towards the limit of the job, so failing often cannot cost more than allowed.
func TestTriesShareTheSpendingLimit(t *testing.T) {
	p := &plant{usd: 0.6, build: step{n: 1000, err: errors.New("broke")}, cfg: &config.Config{Limits: map[string]float64{"usd_per_run": 1, "repair_rounds": 5}}}
	p.start(t)
	if r := p.run(t.Context(), t); p.build.calls != 2 || !strings.Contains(r.Reason, "usd_per_run") {
		t.Errorf("%s: %s, %d runs", r.State, r.Reason, p.build.calls)
	}
}

// A worker that dies costs money too. When that reaches the limit, the reason still says why it died.
// When the limit ended the worker, its exit code says nothing.
func TestTheLimitDoesNotHideWhyAWorkerDied(t *testing.T) {
	limit := &config.Config{Limits: map[string]float64{"usd_per_run": 1}}
	p := &plant{usd: 2, exit: 137, build: step{n: 1000, err: errors.New("-")}, cfg: limit}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "failed" || !strings.Contains(r.Reason, "usd_per_run") || !strings.Contains(r.Reason, "the worker ended with exit code 137") {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
	p = &plant{exit: 137, build: step{n: 1000, err: errors.New("-")}, cfg: limit}
	p.talk = func(ctx context.Context) { audit.Settle(ctx, contract.Usage{USD: 2, Measured: true}) }
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "failed" || !strings.Contains(r.Reason, "usd_per_run") || strings.Contains(r.Reason, "137") {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
}

// The settings change while the writer works. The job keeps its number of tries and the size of its
// worker, also in the tries that come after the change.
func TestAJobKeepsItsTries(t *testing.T) {
	settings := func(tries, mb float64) *config.Config {
		return &config.Config{Limits: config.Limits{"repair_rounds": tries, "worker_memory_mb": mb}}
	}
	for name, c := range map[string]struct {
		first, then *config.Config
		runs, mb    int
	}{
		"more":    {settings(1, 4096), settings(4, 8192), 2, 4096},
		"fewer":   {settings(4, 8192), settings(0, 4096), 5, 8192},
		"control": {settings(4, 8192), nil, 5, 8192},
	} {
		now := c.first
		p := &plant{build: step{n: 1000, err: errors.New("broke")}, cfg: c.first, killAt: 1, newest: func() *config.Config { return now }}
		p.kill = func() {
			if c.then != nil {
				now = c.then
			}
		}
		p.start(t)
		r := p.run(t.Context(), t)
		if len(p.sizes) != c.runs || r.State != "failed" {
			t.Errorf("%s: %d runs of the writer, want %d: %s", name, len(p.sizes), c.runs, r.Reason)
		}
		for _, l := range p.sizes {
			if l.MemoryMB != c.mb {
				t.Errorf("%s: a worker with %d MB", name, l.MemoryMB)
			}
		}
	}
}

// One number for the whole job: a job that fails in another step each time ends as well.
func TestAllStepsShareTheTries(t *testing.T) {
	broke := errors.New("broke")
	p := &plant{plan: step{n: 1, err: broke}, build: step{n: 1, err: broke}, check: step{n: 1, err: broke}, ci: []string{"failed"}}
	p.start(t)
	r := p.run(t.Context(), t)
	if got := p.tries(t); r.State != "refused" || len(got) != 3 || !strings.Contains(r.Reason, "no repair round is left (no try is left, 3 of 3 are used)") {
		t.Errorf("%s: %s, %+v", r.State, r.Reason, got)
	}
}

// A CI that failed by chance runs again for the same change, without a second round of checks.
func TestTheSameChangeIsNotCheckedTwice(t *testing.T) {
	p := &plant{ci: []string{"failed", "failed", "passed"}}
	p.start(t)
	r := p.run(t.Context(), t)
	if r.State != "opened" || p.check.calls != 1 || len(p.heads) != 3 {
		t.Errorf("%s: %s, %d checks, %d commits", r.State, r.Reason, p.check.calls, len(p.heads))
	}
	if len(p.fed) != 3 || !strings.Contains(p.fed[1], "log of the CI") {
		t.Errorf("the writer got %q", p.fed)
	}

	// Control: another change is checked, also when it comes after an unchanged one.
	p = &plant{ci: []string{"failed", "failed", "passed"}, writes: []string{"a\n", "a\n", "b\n"}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" || p.check.calls != 2 {
		t.Errorf("control: %s: %s, %d checks", r.State, r.Reason, p.check.calls)
	}

	// Control: a change that the checks refused never counts as checked.
	p = &plant{refused: "bad"}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "refused" || p.check.calls != 4 || p.opened {
		t.Errorf("refused: %s: %s, %d checks", r.State, r.Reason, p.check.calls)
	}
}

// A CI that failed once exists. When it says nothing about the repair, the job must not look fine.
func TestSilenceAfterARedCI(t *testing.T) {
	p := &plant{ci: []string{"failed", "none"}}
	p.start(t)
	for range 2 { // also in a later run
		if r := p.run(t.Context(), t); r.State != "failed" || !strings.Contains(r.Reason, "no result for the repair") {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
	}
	p.ci = []string{"passed"}
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Errorf("the CI is well again: %s: %s", r.State, r.Reason)
	}
	p = &plant{ci: []string{"none"}} // control: nobody knows of a CI
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Errorf("control: %s: %s", r.State, r.Reason)
	}
}

type leases struct{ taken, held int }

func (l *leases) Acquire(context.Context, string, []string) (func(), error) {
	l.taken++
	l.held++
	return func() { l.held-- }, nil
}

// A kill in the middle of a repair: the next run goes on, with the tries that are left.
func TestARepairGoesOnAfterARestart(t *testing.T) {
	stopped := func(p *plant) {
		p.start(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p.kill, p.killAt = cancel, 2 // the first run of the writer makes the change, the second one is the repair
		p.ci = append([]string{"failed"}, p.ci...)
		if r := p.run(ctx, t); r.State != "failed" || !p.opened || len(p.tries(t)) != 1 {
			t.Fatalf("the first run: %s: %s, %+v", r.State, r.Reason, p.tries(t))
		}
		p.fed, p.killAt = nil, 0
	}

	p := &plant{writes: []string{"a\n", "b\n"}, ci: []string{"passed"}}
	stopped(p)
	if r := p.run(t.Context(), t); r.State != "opened" || len(p.fed) != 1 || !strings.Contains(p.fed[0], "log of the CI") || len(p.heads) != 2 {
		t.Errorf("%s: %s, the writer got %q, %d commits", r.State, r.Reason, p.fed, len(p.heads))
	}
	if got := p.tries(t); len(got) != 2 || got[1].Try != 2 {
		t.Errorf("a restart must not give new tries: %+v", got)
	}

	p = &plant{ci: []string{"failed"}}
	stopped(p)
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 2 || !strings.Contains(r.Reason, "3 of 3") {
		t.Errorf("never works: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// The writer works again, so the job needs its lease again, and gives it back.
	l := &leases{}
	p = &plant{writes: []string{"a\n", "b\n"}, ci: []string{"passed"}}
	stopped(p)
	p.scheduler = l
	if r := p.run(t.Context(), t); r.State != "opened" || l.taken != 1 || l.held != 0 {
		t.Errorf("%s: %s, %+v", r.State, r.Reason, l)
	}

	p = &plant{ci: []string{"passed"}}
	stopped(p)
	p.closed = true
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 0 || !strings.Contains(r.Reason, "somebody else") {
		t.Errorf("a closed request: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	p = &plant{ci: []string{"passed"}}
	stopped(p)
	p.gates = &no{}
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 0 || !strings.Contains(r.Reason, "a person said no") {
		t.Errorf("a policy that changed: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
}

// The log is for many eyes, so a cause with a secret says only that there was one.
func TestACauseHoldsNoSecret(t *testing.T) {
	p := &plant{plan: step{n: 1, err: errors.New("no answer for hush-hush")}}
	p.start(t)
	p.run(t.Context(), t)
	if got := p.tries(t); len(got) != 1 || strings.Contains(got[0].Cause, "hush") || !strings.Contains(got[0].Cause, "withheld") {
		t.Errorf("%+v", got)
	}
	p = &plant{plan: step{n: 1, err: errors.New(strings.Repeat("long\n", 1000))}}
	p.start(t)
	p.run(t.Context(), t)
	if got := p.tries(t); len(got) != 1 || len(got[0].Cause) > 600 || strings.Contains(got[0].Cause, "\n") {
		t.Errorf("%+v", got)
	}
}

// The text of git is the only thing that says why it failed, so ask the git of this machine.
func TestWhatGitSays(t *testing.T) {
	for code, want := range map[int]bool{401: false, 403: false, 404: false, 500: true, 503: true} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		_, err := patch.Git(t.Context(), t.TempDir(), nil, nil, "ls-remote", s.URL+"/a/app.git")
		s.Close()
		if err == nil || mayPass(t.Context(), err) != want {
			t.Errorf("%d: another try %v, want %v: %v", code, !want, want, err)
		}
	}
}

// A git server can repeat what it was sent. The reason of a failed job goes into the log, the ledger and the panel.
func TestTheReasonOfAJobHoldsNoSecret(t *testing.T) {
	for said, want := range map[string]string{"hush-hush": "[secret]", "the disk is full": "the disk is full"} { // the second one is the control
		p := &plant{}
		p.start(t)
		hook := filepath.Join(p.repo, "hooks", "pre-receive")
		if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o700), os.WriteFile(hook, []byte("#!/bin/sh\necho "+said+" >&2\nexit 1\n"), 0o700)); err != nil {
			t.Fatal(err)
		}
		r := p.run(t.Context(), t)
		if r.State != "failed" || !strings.Contains(r.Reason, want) || !strings.Contains(r.Reason, "declined") {
			t.Errorf("%s: %q", r.State, r.Reason)
		}
		filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
			if d == nil || d.IsDir() || strings.HasPrefix(path, p.repo) {
				return err
			}
			if b, _ := os.ReadFile(path); strings.Contains(string(b), "hush-hush") {
				t.Errorf("%s holds the secret", path)
			}
			return err
		})
	}
}

func TestALongCIIsAskedLessOften(t *testing.T) {
	poll := ciPoll
	defer func() { ciPoll = poll }()
	ciPoll = 10 * time.Second
	looks := 0
	for waited := time.Duration(0); waited < 15*time.Minute; waited += ciPause(waited) {
		looks++
	}
	if looks > 40 { // it was 90
		t.Errorf("%d looks at a CI of 15 minutes", looks)
	}
	if ciPause(0) != 10*time.Second || ciPause(time.Hour) != time.Minute {
		t.Error("the first pause is", ciPause(0), "and a late one", ciPause(time.Hour))
	}
}

// unhurried is a forge whose CI has not finished when somebody looks at a commit for the first time.
type unhurried struct {
	*plant
	seen map[string]bool
}

func (s unhurried) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	st, err := s.plant.State(ctx, repo, id)
	if !s.seen[st.Head] {
		s.seen[st.Head], st.CI = true, "pending"
	}
	return st, err
}

// While the CI runs, the place of the job belongs to somebody else. The job has it again before it works.
func TestAJobRestsWhileItOnlyWaits(t *testing.T) {
	rests, resting, idle := 0, false, 0
	p := &plant{ci: []string{"failed", "passed"}, writes: []string{"one\n", "two\n"}, talk: func(context.Context) {
		if resting {
			idle++
		}
	}}
	p.start(t)
	r := p.router(t)
	r.forge = unhurried{p, map[string]bool{}}
	r.Rest = func() func(context.Context) error {
		if resting {
			t.Error("it rests twice")
		}
		rests, resting = rests+1, true
		return func(ctx context.Context) error { resting = false; return ctx.Err() }
	}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if got := r.Results(); len(got) != 1 || got[0].State != "opened" {
		t.Fatalf("%+v", got)
	}
	if len(p.fed) != 2 || rests != 2 || idle != 0 || resting {
		t.Errorf("%d runs of the writer, %d of them without a place, %d rests, still resting: %v", len(p.fed), idle, rests, resting)
	}
}

// The disk gets full at each point of a job, a little later each time. A run that says "opened" has it in the log,
// the log stays whole, and the next run ends well with one request.
func TestTheDiskGetsFullAtEachPoint(t *testing.T) {
	if !fulldisk.Alone(t) {
		return
	}
	ends := map[string]int{}
	for room := int64(0); ends["opened"] == 0; room += 150 { // less than any record
		p := &plant{}
		p.start(t)
		file := filepath.Join(p.dir, "audit.jsonl")
		// The log is the longest file, so nothing else hits the limit.
		for range 20 {
			if _, err := p.log.Append("test", "note", "", strings.Repeat("x", 5000)); err != nil {
				t.Fatal(err)
			}
		}
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		var r Result
		fulldisk.During(t, info.Size()+room, func() { r = p.run(t.Context(), t) })
		ends[r.State]++
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		whole := b[:bytes.LastIndexByte(b, '\n')+1] // the next append removes half a line
		if said := bytes.Contains(whole, []byte(`"action":"job.opened"`)); (r.State == "opened") != said || r.State != "opened" && r.State != "failed" {
			t.Errorf("%d bytes of room: %s: %s, in the log: %t", room, r.State, r.Reason, said)
		}
		if next := p.run(t.Context(), t); next.State != "opened" && next.State != "exists" || !p.opened {
			t.Errorf("%d bytes of room, the next run: %s: %s", room, next.State, next.Reason)
		}
		if _, _, err := audit.Verify(file, 0, ""); err != nil {
			t.Errorf("%d bytes of room: %v", room, err)
		}
	}
	if ends["failed"] < 5 {
		t.Errorf("setup: the disk was hardly ever full: %v", ends)
	}
}
