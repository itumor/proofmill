// Package router takes one ticket through plan, sandbox, checks and request. It knows the ports
// and no provider. It is the only part that pushes.
package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	proofmill "github.com/sortie-ai/sortie"
	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/patch"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
)

type Result struct {
	Ticket   string   `json:"ticket"`
	State    string   `json:"state"` // opened, exists, planned, waiting, checked, refused, failed
	Requests []string `json:"requests,omitempty"`
	Reason   string   `json:"reason,omitempty"`
}

// Bad reports whether the job must not be handed over.
func (r Result) Bad() bool { return r.State == "refused" || r.State == "failed" }

// Router does the jobs of one route. It implements factoryjob.Runner.
type Router struct {
	Intake ports.Intake

	cfg         *config.Config
	route       config.Route
	log         *audit.Log
	actor, role string

	planner   ports.Planner
	scheduler ports.Scheduler
	sandbox   ports.Sandbox
	writer    ports.Sandbox // the sandbox, or another factory as the engine of the route
	forge     ports.Forge
	checks    []ports.Check
	memory    ports.Memory
	gates     ports.Gates
	models    ports.Models

	mu      sync.Mutex
	results []Result
}

// New makes the providers of one route. data is a private folder of the route.
func New(c *config.Config, route config.Route, log *audit.Log, actor, role, data string) (*Router, error) {
	r := &Router{cfg: c, route: route, log: log, actor: actor, role: role}
	env := ports.Env{Config: c, Route: route, Data: data, Record: r.record}
	var err error
	one := func(port string, get func() (bool, error)) {
		if err != nil {
			return
		}
		var ok bool
		if ok, err = get(); err == nil && !ok && slices.Contains([]string{"intake", "plan", "sandbox", "gates", "model_choice"}, port) {
			err = fmt.Errorf("feature %s is off, and no job runs without it", port)
		}
	}
	one("intake", func() (ok bool, err error) { r.Intake, ok, err = ports.One[ports.Intake](env, "intake"); return })
	one("plan", func() (ok bool, err error) { r.planner, ok, err = ports.One[ports.Planner](env, "plan"); return })
	one("scheduler", func() (ok bool, err error) {
		r.scheduler, ok, err = ports.One[ports.Scheduler](env, "scheduler")
		return
	})
	one("sandbox", func() (ok bool, err error) { r.sandbox, ok, err = ports.One[ports.Sandbox](env, "sandbox"); return })
	r.writer = r.sandbox
	if command, ok := strings.CutPrefix(route.Engine, "exec:"); ok && err == nil {
		if ports.NewEngine == nil {
			return nil, errors.New("this version cannot use an external engine yet")
		}
		r.writer, err = ports.NewEngine(env, command)
	}
	one("memory", func() (ok bool, err error) { r.memory, ok, err = ports.One[ports.Memory](env, "memory"); return })
	one("gates", func() (ok bool, err error) { r.gates, ok, err = ports.One[ports.Gates](env, "gates"); return })
	one("model_choice", func() (ok bool, err error) { r.models, ok, err = ports.One[ports.Models](env, "model_choice"); return })
	for _, port := range []string{"tests", "deeper_checks", "review_agent"} { // cheap ones first
		one(port, func() (bool, error) {
			list, err := ports.Get[ports.Check](env, port)
			r.checks = append(r.checks, list...)
			return true, err
		})
	}
	if err != nil {
		return nil, err
	}
	// The forge is needed to read the repo, also when feature request is off.
	r.forge, err = Forge(env)
	return r, err
}

// Forge makes the forge of a route, also when feature request is off.
func Forge(env ports.Env) (ports.Forge, error) {
	if f, ok, err := ports.One[ports.Forge](env, "request"); ok || err != nil {
		return f, err
	}
	on := *env.Config
	on.Features = map[string]config.Feature{"request": {On: true, Settings: map[string]any{"provider": firstName(env.Config.Feature("request"))}}}
	env.Config = &on
	f, _, err := ports.One[ports.Forge](env, "request")
	return f, err
}

func firstName(f config.Feature) string { return f.Names()[0] }

func (r *Router) record(action, job string, detail any) error {
	_, err := r.log.Append(r.actor, action, job, detail)
	return err
}

// Results returns what happened so far.
func (r *Router) Results() []Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.results)
}

// Verify checks that the forge accepts the router's credential for every repo.
func (r *Router) Verify(ctx context.Context) error {
	for _, repo := range r.route.To.Repos {
		if _, err := r.forge.Base(ctx, repo); err != nil {
			return err
		}
	}
	return nil
}

// Do runs one job. An error means that there is no request.
func (r *Router) Do(ctx context.Context, issue domain.Issue) (domain.TokenUsage, error) {
	j := &job{Router: r, res: Result{Ticket: issue.Identifier}}
	defer func() {
		if j.tmp != "" {
			os.RemoveAll(j.tmp)
		}
	}()
	state, err := j.run(ctx, issue)
	j.res.State = state
	if err != nil {
		j.res.Reason = err.Error()
	}
	r.mu.Lock()
	r.results = append(r.results, j.res)
	r.mu.Unlock()
	used := domain.TokenUsage{InputTokens: j.usage.InputTokens, OutputTokens: j.usage.OutputTokens, TotalTokens: j.usage.InputTokens + j.usage.OutputTokens}
	if err := r.record("job."+state, j.res.Ticket, map[string]any{"result": j.res, "usage": j.usage}); err != nil {
		return used, err // without a record, no success
	}
	if j.res.Bad() {
		return used, errors.New(j.res.Reason)
	}
	return used, nil
}

type job struct {
	*Router
	res    Result
	usage  contract.Usage
	tmp    string
	ticket contract.Ticket
	plan   contract.Plan
	units  []*unit
}

// unit is the part of a job in one repo.
type unit struct {
	repo, base, clone string
	url               string
	env, secrets      []string
	files, scope      []string
	patch             []byte
	evidence          []contract.Evidence
	tree              string // the worker's files of the last round
	round             int
}

func (j *job) branch() string { return proofmill.Name + "/" + j.ticket.Key }

func (j *job) allowed(d ports.Decision, action string) (bool, error) {
	err := j.record("gate."+action, j.ticket.Key, d)
	return d.Allow && err == nil, err
}

func (j *job) run(ctx context.Context, issue domain.Issue) (string, error) {
	var given *contract.Plan
	var err error
	if j.ticket, given, err = j.Intake.Ticket(ctx, issue); err != nil {
		return "failed", err
	}
	d := j.gates.Authorize(ports.AuthRequest{Actor: j.actor, Role: j.role, Action: "start", Job: j.ticket.Key})
	if ok, err := j.allowed(d, "start"); err != nil {
		return "failed", err
	} else if !ok {
		return "refused", errors.New(d.Reason)
	}

	if state, err := j.makePlan(ctx, given); state != "" {
		return state, err
	}
	class := j.plan.RiskClass
	level := j.route.Level(class, j.cfg.Protected())
	if level == "observe" {
		return "planned", nil
	}
	if d, err = j.gates.Approved(ctx, j.ticket.Key, j.ticket.Author, j.plan); err != nil {
		return "failed", err
	}
	if ok, err := j.allowed(d, "plan"); err != nil {
		return "failed", err
	} else if d.Wait {
		return "waiting", errors.New(d.Reason)
	} else if !ok {
		return "refused", errors.New(d.Reason)
	}

	if j.scheduler != nil {
		var areas []string
		for _, c := range j.plan.Changes {
			for _, f := range c.Files {
				areas = append(areas, c.Repo+":"+f)
			}
		}
		release, err := j.scheduler.Acquire(ctx, j.ticket.Key, areas)
		if err != nil {
			return "failed", err
		}
		defer release()
	}

	if state, err := j.prepare(ctx); state != "" {
		return state, err
	}
	for _, u := range j.units {
		if state, err := j.write(ctx, u); state != "" {
			return state, err
		}
	}
	if !j.cfg.Feature("request").On {
		return "checked", errors.New("feature request is off, so nothing was pushed")
	}
	return j.publish(ctx, level)
}

func (j *job) makePlan(ctx context.Context, given *contract.Plan) (string, error) {
	in := ports.PlanIn{Ticket: j.ticket, Given: given, Repos: j.route.To.Repos}
	if j.memory != nil {
		for _, repo := range in.Repos {
			l, err := j.memory.Recall(ctx, repo, j.ticket)
			if err != nil {
				return "failed", err
			}
			in.Lessons = append(in.Lessons, l...)
		}
	}
	p, used, err := j.planner.Plan(ctx, in)
	j.usage = j.usage.Add(used)
	if err != nil {
		return "failed", err
	}
	if err := contract.ValidatePlan(p); err != nil {
		return "refused", err
	}
	seen := map[string]bool{}
	for _, c := range p.Changes {
		if !slices.Contains(in.Repos, c.Repo) || seen[c.Repo] {
			return "refused", fmt.Errorf("refused: the plan names repo %q twice or outside the route", c.Repo)
		}
		seen[c.Repo] = true
	}
	j.plan = p
	if err := j.record("plan", j.ticket.Key, map[string]any{"plan": p, "lessons": lessonPaths(in.Lessons)}); err != nil {
		return "failed", err
	}
	return "", nil
}

func lessonPaths(l []ports.Lesson) []string {
	out := []string{}
	for _, x := range l {
		out = append(out, x.Path)
	}
	return out
}

// prepare clones every repo of the plan, in merge order, and stops when the job was done before.
func (j *job) prepare(ctx context.Context) (string, error) {
	order := j.route.To.Order
	if len(order) == 0 {
		order = j.route.To.Repos
	}
	var err error
	if j.tmp, err = os.MkdirTemp("", "proofmill-job-"); err != nil {
		return "failed", err
	}
	found := 0
	for _, repo := range order {
		i := slices.IndexFunc(j.plan.Changes, func(c contract.Change) bool { return c.Repo == repo })
		if i < 0 {
			continue
		}
		u := &unit{repo: repo, scope: j.plan.Changes[i].Files}
		if u.base, err = j.forge.Base(ctx, repo); err != nil {
			return "failed", err
		}
		old, err := j.forge.Find(ctx, repo, u.base, j.branch())
		switch {
		case err == nil:
			found++
			j.res.Requests = append(j.res.Requests, old.URL)
			continue
		case !errors.Is(err, ports.ErrNotFound):
			return "failed", err
		}
		u.url, u.env, u.secrets = j.forge.Remote(repo)
		u.clone = filepath.Join(j.tmp, fmt.Sprintf("clone-%d", i))
		if _, err := patch.Git(ctx, j.tmp, u.env, nil, "clone", "--quiet", "--depth", "1", "--no-tags", "--branch", u.base, "--", u.url, u.clone); err != nil {
			return "failed", err
		}
		j.units = append(j.units, u)
	}
	if found == len(j.plan.Changes) {
		return "exists", nil
	}
	if found > 0 {
		return "failed", fmt.Errorf("%d of %d requests exist already, so a person has to look", found, len(j.plan.Changes))
	}
	return "", nil
}

// write lets the worker change one repo until all checks pass or the repair rounds are used up.
func (j *job) write(ctx context.Context, u *unit) (string, error) {
	w, err := j.models.Worker("writer")
	if err != nil {
		return "failed", err
	}
	if strings.HasPrefix(j.route.Engine, "exec:") {
		w.Model = j.route.Engine
	}
	limits := contract.Limits{CPU: 1, MemoryMB: 1024, TimeoutS: 600, USD: j.cfg.Limit("usd_per_run")}
	rounds := int(j.cfg.Limit("repair_rounds"))
	u.tree = u.clone
	feedback := ""
	for ; ; u.round++ {
		result := filepath.Join(j.tmp, fmt.Sprintf("result-%s-%d", filepath.Base(u.clone), u.round), "tree")
		if err := os.MkdirAll(result, 0o700); err != nil {
			return "failed", err
		}
		o, err := j.writer.Run(ctx, ports.Run{Image: w.Image, Source: u.tree, Plan: j.plan, Ticket: j.ticket, Feedback: feedback,
			Command: w.Command, Limits: limits, Role: "writer", Result: result})
		j.usage = j.usage.Add(o.Usage)
		if err == nil && o.ExitCode != 0 {
			err = fmt.Errorf("the worker ended with exit code %d", o.ExitCode)
		}
		if err != nil {
			return "failed", err
		}
		u.tree = result
		why, err := j.judge(ctx, u, w)
		if err != nil {
			return "failed", err
		}
		if err := j.record("round", j.ticket.Key, map[string]any{"repo": u.repo, "round": u.round, "patch_sha256": patch.Sum(u.patch),
			"files": u.files, "evidence": u.evidence, "refused": why}); err != nil {
			return "failed", err
		}
		if why == "" {
			return "", nil
		}
		if u.round >= rounds {
			return "refused", errors.New(why)
		}
		feedback = why
		for _, e := range u.evidence {
			if e.Result == "failed" {
				feedback += "\n\n" + e.Name + ": " + e.Summary + "\n" + e.Log
			}
		}
	}
}

// judge computes the patch, applies it to the clean clone and runs every check.
// It returns why the patch is refused, or "".
func (j *job) judge(ctx context.Context, u *unit, w ports.Worker) (string, error) {
	u.files, u.evidence = nil, nil
	for _, args := range [][]string{{"reset", "--quiet", "--hard", "HEAD"}, {"clean", "--quiet", "-ffdx"}} {
		if _, err := patch.Git(ctx, u.clone, nil, nil, args...); err != nil {
			return "", err
		}
	}
	var err error
	if u.patch, err = patch.Diff(ctx, u.clone, u.tree); err != nil {
		return "", err
	}
	if u.files, err = patch.Apply(ctx, u.clone, u.patch, u.scope, u.secrets); err != nil {
		return err.Error(), nil
	}
	if c := patch.Class(u.files); c != "" && c != j.plan.RiskClass {
		return fmt.Sprintf("refused: the change belongs to class %s, the plan says %s", c, j.plan.RiskClass), nil
	}
	u.evidence = []contract.Evidence{{Name: "patch", Result: "passed", Summary: fmt.Sprintf("%d files in scope, no secret found, within size limits", len(u.files))}}
	for _, c := range j.checks {
		ev, used, err := c.Check(ctx, ports.CheckIn{Job: j.ticket.Key, Ticket: j.ticket, Plan: j.plan, Repo: u.repo, Clone: u.clone, Patch: u.patch,
			Packs: j.route.Pack, Image: w.Image, WriterModel: w.Model, Sandbox: j.sandbox, Models: j.models})
		j.usage = j.usage.Add(used)
		if err != nil {
			return "", err
		}
		for _, e := range ev {
			if kind := patch.FindSecret([]byte(e.Log+"\n"+e.Summary), u.secrets); kind != "" {
				e.Log, e.Summary = "", "[text withheld: it contains a "+kind+"]"
			}
			u.evidence = append(u.evidence, e)
			if e.Result != "passed" && e.Result != "skipped" {
				return fmt.Sprintf("refused: check %q failed with %s", e.Name, e.Summary), nil
			}
		}
	}
	return "", nil
}

// publish pushes every repo and opens the requests in merge order.
// ponytail: a crash between push and open leaves a branch that blocks the next run; the
// scheduler with its leases (feature 3) has to pick that up.
func (j *job) publish(ctx context.Context, level string) (string, error) {
	title := j.ticket.Key + ": " + oneLine(j.ticket.Title)
	seq, hash := j.log.Checkpoint()
	texts := make([]string, len(j.units))
	for i, u := range j.units {
		texts[i] = body(j.ticket, j.plan, u, seq, hash)
		if kind := patch.FindSecret([]byte(title+"\n"+texts[i]), u.secrets); kind != "" {
			return "refused", fmt.Errorf("refused: the ticket or plan contains a %s", kind)
		}
		id := []string{"GIT_AUTHOR_NAME=" + proofmill.Name, "GIT_AUTHOR_EMAIL=proofmill@localhost",
			"GIT_COMMITTER_NAME=" + proofmill.Name, "GIT_COMMITTER_EMAIL=proofmill@localhost"}
		// Checks ran in this folder's copy only, so the staged patch is still the one that was judged.
		if _, err := patch.Git(ctx, u.clone, id, []byte(title+"\n"), "commit", "--quiet", "--no-verify", "-F", "-"); err != nil {
			return "failed", err
		}
	}
	for _, u := range j.units {
		if _, err := patch.Git(ctx, u.clone, u.env, nil, "push", "--quiet", u.url, "HEAD:refs/heads/"+j.branch()); err != nil {
			return "failed", err
		}
	}
	var opened []ports.Request
	for i, u := range j.units {
		text := texts[i]
		if len(j.res.Requests) > 0 {
			text += "\nMerge first: " + strings.Join(j.res.Requests, ", ") + "\n"
		}
		req, err := j.forge.Open(ctx, ports.OpenIn{Repo: u.repo, Base: u.base, Branch: j.branch(), Title: title, Body: text, DependsOn: slices.Clone(j.res.Requests),
			PatchSHA256: patch.Sum(u.patch), Evidence: u.evidence})
		if err != nil {
			return "failed", err
		}
		opened = append(opened, req)
		j.res.Requests = append(j.res.Requests, req.URL)
	}
	for i, u := range j.units {
		d, err := j.gates.Opened(ctx, ports.Opened{Job: j.ticket.Key, Repo: u.repo, Class: j.plan.RiskClass, Level: level, Request: opened[i], Evidence: u.evidence, Forge: j.forge})
		if err != nil {
			return "failed", err
		}
		if err := j.record("gate.merge", j.ticket.Key, d); err != nil {
			return "failed", err
		}
	}
	return "opened", nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// fence shows untrusted text literally: no mention, link or image in it becomes active.
func fence(s string) string {
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	return f + "text\n" + strings.TrimRight(s, "\n") + "\n" + f + "\n"
}

func body(t contract.Ticket, p contract.Plan, u *unit, seq int, hash string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Opened by %s.\n\n**Ticket and plan**\n\n", proofmill.Name)
	b.WriteString(fence(fmt.Sprintf("Ticket:   %s (%s)\nScope:    %s\nFiles:    %s\nRisk:     %s\nExpected: %s\nRepairs:  %d",
		t.Key, t.URL, oneLine(p.Scope), strings.Join(u.scope, ", "), p.RiskClass, oneLine(p.ExpectedResult), u.round)))
	b.WriteString("\n**Evidence**\n\n")
	for _, e := range u.evidence {
		s := fmt.Sprintf("%s: %s (%s)", oneLine(e.Name), e.Result, e.Summary)
		if e.Log != "" {
			s += "\n" + e.Log
		}
		b.WriteString(fence(s) + "\n")
	}
	fmt.Fprintf(&b, "Patch SHA-256: `%s`\nAudit record: %d, `%s`\n", patch.Sum(u.patch), seq, hash)
	return b.String()
}
