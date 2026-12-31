package provider

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/quota"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/factory/trace"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/packs"
)

// One adapter for each port turns the Go interface into calls of an external program. after_merge
// and memory register their own, next to their interface.
func init() {
	register("intake", func(p *Program, e ports.Env) (ports.Intake, error) { return newIntake(p, e) })
	register("plan", func(p *Program, e ports.Env) (ports.Planner, error) { return planner{p, model(e, "planner")}, nil })
	register("scheduler", func(p *Program, e ports.Env) (ports.Scheduler, error) { return scheduler{p, e.Record, leaseTTL}, nil })
	register("sandbox", func(p *Program, _ ports.Env) (ports.Sandbox, error) { return Sandbox{p}, nil })
	register("request", func(p *Program, e ports.Env) (ports.Forge, error) { return newForge(p, e) })
	register("tests", func(p *Program, e ports.Env) (ports.Check, error) { return tests{p, e}, nil })
	register("review_agent", func(p *Program, e ports.Env) (ports.Check, error) { return review{p, model(e, "reviewer")}, nil })
	register("deeper_checks", func(p *Program, _ ports.Env) (ports.Check, error) { return deeper{p}, nil })
	register("gates", newGates)
	register("model_choice", func(p *Program, e ports.Env) (ports.Models, error) { return models{p, e}, nil })
	// The audit log itself stays built in. An external program gets a copy from
	// `proofmill audit-mirror`.
	config.Built["audit"] = append(config.Built["audit"], "exec")
	ports.AskWay = askWay
}

func register[T any](port string, make func(*Program, ports.Env) (T, error)) {
	ports.Register(port, "exec", func(e ports.Env) (T, error) {
		p, err := New(e)
		if err != nil {
			var none T
			return none, err
		}
		return make(p, e)
	})
}

func model(e ports.Env, or string) string {
	if m, ok := e.Settings["model"].(string); ok {
		return m
	}
	return or
}

// ---- plan

type planner struct {
	p    *Program
	role string
}

func (x planner) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if in.Given != nil { // a person wrote it in the ticket; the router checks it like any other
		return *in.Given, contract.Usage{}, nil
	}
	doc := struct {
		Ticket  contract.Ticket `json:"ticket"`
		Repos   []string        `json:"repos"`
		Lessons []string        `json:"lessons,omitempty"`
		Role    string          `json:"model_role"`
		Refused string          `json:"refused,omitempty"`
		Base    string          `json:"base,omitempty"`
	}{in.Ticket, in.Repos, nil, x.role, in.Refused, in.Base}
	for _, l := range in.Lessons {
		doc.Lessons = append(doc.Lessons, l.Text)
	}
	var out struct {
		Plan  *contract.Plan
		Usage contract.Usage
		Error string
	}
	state, err := x.p.Job(ctx, "plan", 0, doc, &out)
	if err == nil && (state != "succeeded" || out.Plan == nil) {
		err = fmt.Errorf("the external planner made no plan: %s", out.Error)
	}
	if err != nil {
		return contract.Plan{}, out.Usage, err
	}
	return *out.Plan, out.Usage, nil
}

// ---- scheduler

const leaseTTL = 60 * time.Second

type scheduler struct {
	p      *Program
	record func(action, job string, detail any) error
	ttl    time.Duration
}

func (x scheduler) Acquire(ctx context.Context, job string, areas []string) (func(), error) {
	areas = slices.Clone(areas)
	slices.Sort(areas) // the same order for each job, so two jobs cannot wait for each other
	areas = slices.Compact(areas)
	ttl := int(x.ttl.Seconds())
	var leases []string
	release := func() {
		late, stop := context.WithTimeout(context.WithoutCancel(ctx), x.p.Timeout)
		defer stop()
		for _, l := range leases {
			var ignored json.RawMessage
			if err := x.p.Call(late, "scheduler", "release", Key("release", l), map[string]string{"lease": l}, &ignored); err != nil {
				x.record("lease.stuck", job, map[string]string{"lease": l, "error": err.Error()}) // it expires
			}
		}
	}
	for _, area := range areas {
		for {
			var got struct {
				Granted bool
				Lease   string
			}
			err := x.p.Call(ctx, "scheduler", "acquire", Key("acquire", job, area, time.Now().UnixNano()), map[string]any{"area": area, "job": job, "ttl_s": ttl}, &got)
			if err == nil && got.Granted && got.Lease == "" {
				err = errors.New("the scheduler granted an area without a lease")
			}
			if err != nil {
				release()
				return nil, err
			}
			if got.Granted {
				leases = append(leases, got.Lease)
				break
			}
			select {
			case <-ctx.Done():
				release()
				return nil, ctx.Err()
			case <-time.After(x.p.Poll):
			}
		}
	}
	quit := make(chan struct{})
	var done sync.WaitGroup
	done.Go(func() {
		t := time.NewTicker(x.ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-ctx.Done():
				return
			case <-t.C:
			}
			for _, l := range leases {
				var got struct{ Granted bool }
				err := x.p.Call(ctx, "scheduler", "renew", Key("renew", l, time.Now().UnixNano()), map[string]any{"lease": l, "ttl_s": ttl}, &got)
				if ctx.Err() == nil && (err != nil || !got.Granted) {
					// ponytail: the port cannot stop a job whose lease is lost, so it is recorded only
					x.record("lease.lost", job, map[string]any{"lease": l})
				}
			}
		}
	})
	return sync.OnceFunc(func() { close(quit); done.Wait(); release() }), nil
}

// ---- sandbox, also used for another factory as the engine

type Sandbox struct{ P *Program }

// Ready only finds the program. What it needs beyond that shows with the first job.
func (x Sandbox) Ready(context.Context, string) error {
	_, err := lookPath(x.P)
	return err
}

func (x Sandbox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	tmp, remove, err := scratch.Dir("proofmill-exchange-")
	if err != nil {
		return ports.Outcome{}, err
	}
	defer remove()
	archive := filepath.Join(tmp, "source.tar")
	if err := pack(r.Source, archive); err != nil {
		return ports.Outcome{}, err
	}
	if _, ok := x.P.Settings["timeout_s"]; ok { // another factory can need longer than our own sandbox
		r.Limits.TimeoutS = int(x.P.Total / time.Second)
	}
	in := map[string]any{"image": r.Image, "source_archive": archive, "plan": r.Plan, "command": r.Command, "limits": r.Limits}
	if r.Repo != "" {
		in["repo"] = r.Repo
	}
	if r.Feedback != "" {
		in["feedback"] = r.Feedback
	}
	var out struct {
		Patch      string
		Evidence   []contract.Evidence
		Usage      contract.Usage
		Error      string
		Transcript string
		Quota      json.RawMessage `json:"provider_limits"` // read on its own, so that a mistake in it stops no job
	}
	seen := trace.Begin(ctx, r.Role)
	defer seen.End()
	seen.Hide(x.P.secrets...)
	state, err := x.P.Job(ctx, "sandbox", time.Duration(r.Limits.TimeoutS)*time.Second, in, &out)
	if err != nil {
		return ports.Outcome{Usage: out.Usage}, err
	}
	var limits []quota.Limit
	if len(out.Quota) > 0 {
		if err := json.Unmarshal(out.Quota, &limits); err != nil {
			fmt.Fprintln(os.Stderr, "the limits of the provider are not kept:", err)
		}
	}
	for _, l := range limits[:min(len(limits), 20)] {
		seen.Limit(l)
	}
	if out.Transcript != "" {
		seen.Keep(strings.NewReader(out.Transcript))
	}
	o := ports.Outcome{Usage: out.Usage, Log: out.Error}
	for _, e := range out.Evidence {
		o.Log += e.Name + ": " + e.Result + " " + e.Summary + "\n" + e.Log + "\n"
	}
	if len(o.Log) > 64<<10 {
		o.Log = strings.ToValidUTF8(o.Log[len(o.Log)-64<<10:], "")
	}
	if state != "succeeded" {
		o.ExitCode = 1
		return o, nil
	}
	if r.Result == "" {
		return o, nil
	}
	return o, x.fill(ctx, r, out.Patch, filepath.Join(tmp, "clean.tar"))
}

// fill puts the source and the patch into r.Result, which the router compares with the source. The
// patch is hostile, and so is the archive that the program could write to, so the source is packed
// again.
func (x Sandbox) fill(ctx context.Context, r ports.Run, diff, archive string) error {
	// A small patch must not write a lot. Binary data and copies of files can grow without a limit.
	if len(diff) > patch.MaxBytes {
		return fmt.Errorf("the external patch has %d bytes, the limit is %d", len(diff), patch.MaxBytes)
	}
	if strings.ContainsRune(diff, 0) { // a forge shows such a file only as "binary", so nobody can review it
		return errors.New("the external patch holds binary data; send plain text changes only")
	}
	for line := range strings.Lines(diff) {
		// JSON turns bytes that are no text into this sign, so the file would silently change.
		if strings.HasPrefix(line, "+") && strings.ContainsRune(line, utf8.RuneError) {
			return errors.New("the external patch adds text that is no valid UTF-8")
		}
		for _, kind := range []string{"GIT binary patch", "copy from ", "rename from "} {
			if strings.HasPrefix(line, kind) {
				return fmt.Errorf("the external patch holds %q; send plain text changes only", strings.TrimSpace(kind))
			}
		}
	}
	if err := pack(r.Source, archive); err != nil {
		return err
	}
	if err := unpack(archive, r.Result); err != nil {
		return err
	}
	if diff == "" {
		return nil
	}
	env := []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(r.Result)}
	if _, err := patch.Git(ctx, r.Result, env, []byte(diff), "apply", "--whitespace=nowarn", "-"); err != nil {
		return fmt.Errorf("the external patch does not fit: %w", err)
	}
	// git refuses these paths itself. Look again, because a planted .git/config runs commands here.
	return filepath.WalkDir(r.Result, func(name string, d fs.DirEntry, err error) error {
		if err == nil && strings.EqualFold(d.Name(), ".git") {
			return errors.New("the external patch writes to .git")
		}
		return err
	})
}

// pack writes the files of dir to a tar archive, without .git.
func pack(dir, file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	w := tar.NewWriter(f)
	err = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(d.Name(), ".git") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(name); err != nil {
				return err
			}
		case !info.IsDir() && !info.Mode().IsRegular():
			return nil
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: int64(info.Mode().Perm()), Typeflag: tar.TypeReg}
		switch {
		case info.IsDir():
			h.Typeflag, h.Name = tar.TypeDir, h.Name+"/"
		case link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, link
		default:
			h.Size = info.Size()
		}
		if err := w.WriteHeader(h); err != nil || h.Typeflag != tar.TypeReg {
			return err
		}
		in, err := os.Open(name)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(w, in)
		return err
	})
	return errors.Join(err, w.Close())
}

// unpack reads an archive that pack wrote.
func unpack(file, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for r := tar.NewReader(f); ; {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(h.Name, "/")
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		default:
			var w *os.File
			if w, err = root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(h.Mode).Perm()|0o600); err == nil {
				_, err = io.Copy(w, r)
				err = errors.Join(err, w.Close())
			}
		}
		if err != nil {
			return err
		}
	}
}

// ---- checks

// verdicts is what all three check ports share: a check that ends without evidence has not passed.
func verdicts(name, state, problem string, ev []contract.Evidence) []contract.Evidence {
	if state != "succeeded" || len(ev) == 0 {
		if problem == "" {
			problem = "the external check gave no evidence"
		}
		ev = append(ev, contract.Evidence{Name: name, Result: "failed", Summary: state + ": " + problem})
	}
	return ev
}

type checkOut struct {
	Evidence []contract.Evidence
	Error    string
}

// base writes the files of the base commit, without the patch. A repo can leave files out of an
// archive or rewrite them with its attributes, so they are switched off in a clone of its own.
func base(ctx context.Context, in ports.CheckIn) (file string, remove func(), err error) {
	tmp, clean, err := scratch.Dir("proofmill-exchange-")
	if err != nil {
		return "", nil, err
	}
	bare := filepath.Join(tmp, "base.git")
	if _, err = patch.Git(ctx, tmp, nil, nil, "clone", "--quiet", "--bare", "--shared", "--", in.Clone, bare); err == nil {
		err = errors.Join(os.MkdirAll(filepath.Join(bare, "info"), 0o700),
			os.WriteFile(filepath.Join(bare, "info", "attributes"), []byte("* -export-ignore -export-subst -text -eol -ident -filter -working-tree-encoding\n"), 0o600))
	}
	var head, b []byte
	if err == nil {
		head, err = patch.Git(ctx, in.Clone, nil, nil, "rev-parse", "HEAD")
	}
	if err == nil {
		b, err = patch.Git(ctx, bare, nil, nil, "archive", "--format=tar", strings.TrimSpace(string(head)))
	}
	if err == nil {
		file = filepath.Join(tmp, "source.tar")
		err = os.WriteFile(file, b, 0o600)
	}
	return file, func() { clean() }, err
}

type tests struct {
	p *Program
	e ports.Env
}

func (x tests) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	file, remove, err := base(ctx, in)
	if remove != nil {
		defer remove()
	}
	if err != nil {
		return nil, contract.Usage{}, err
	}
	// A patch can rewrite its own tests, so the program has to know which files come from the base.
	list, err := packs.Load(x.e.Config.Dir, in.Packs)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	commands, restore := []string{}, slices.Clone(packs.UsualTests)
	for _, p := range list {
		restore = append(append(restore, p.Restore...), p.Config...)
	}
	for _, c := range in.Plan.AcceptanceChecks {
		commands = append(commands, c.Command)
	}
	if list, ok := x.e.Settings["restore_paths"].([]any); ok {
		for _, v := range list {
			restore = append(restore, fmt.Sprint(v))
		}
	}
	var out checkOut
	state, err := x.p.Job(ctx, "tests", 0, map[string]any{"source_archive": file, "patch": string(in.Patch), "commands": commands, "restore_paths": restore}, &out)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	return verdicts("external tests", state, out.Error, out.Evidence), contract.Usage{}, nil
}

type deeper struct{ p *Program }

func (x deeper) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	file, remove, err := base(ctx, in)
	if remove != nil {
		defer remove()
	}
	if err != nil {
		return nil, contract.Usage{}, err
	}
	head, err := patch.Git(ctx, in.Clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, contract.Usage{}, err
	}
	packs := in.Packs
	if packs == nil {
		packs = []string{}
	}
	var out checkOut
	state, err := x.p.Job(ctx, "deeper_checks", 0, map[string]any{"source_archive": file, "patch": string(in.Patch), "packs": packs,
		"checks_ref": strings.TrimSpace(string(head))}, &out)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	return verdicts("external check", state, out.Error, out.Evidence), contract.Usage{}, nil
}

type review struct {
	p    *Program
	role string
}

func (x review) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	writer := in.WriterModel
	if writer == "" {
		writer = "unknown"
	}
	var out struct {
		Verdict  string
		Model    string
		Usage    contract.Usage
		Error    string
		Findings []struct {
			File     string
			Line     int
			Severity string
			Problem  string
		}
	}
	state, err := x.p.Job(ctx, "review_agent", 0, map[string]any{"ticket": in.Ticket, "diff": string(in.Patch), "model_role": x.role, "writer_model": writer}, &out)
	if err != nil {
		return nil, out.Usage, err
	}
	e := contract.Evidence{Name: "review", Result: "failed", Summary: "verdict " + out.Verdict + " by " + out.Model}
	blockers := 0
	for _, f := range out.Findings {
		e.Log += fmt.Sprintf("%s:%d %s: %s\n", f.File, f.Line, f.Severity, f.Problem)
		if f.Severity == "blocker" {
			blockers++
		}
	}
	switch {
	case state != "succeeded" || out.Verdict == "":
		e.Summary = "no verdict: " + out.Error
	case out.Model == "" || sameModel(out.Model, writer):
		e.Summary = "the reviewer must name a model that is not the writer's"
	case out.Verdict == "approve" && blockers == 0:
		e.Result = "passed"
	}
	return []contract.Evidence{e}, out.Usage, nil
}

// sameModel compares without the provider and without capital letters: the config writes
// anthropic/claude-x, and a program may answer claude-x.
func sameModel(a, b string) bool {
	return strings.EqualFold(path.Base(a), path.Base(b))
}

// ---- gates

// gates asks the built-in rules and the external program. Both must agree, so a company can make
// the rules stricter and not weaker.
type gates struct {
	p     *Program
	inner ports.Gates

	mu   sync.Mutex
	last map[string]ports.AuthRequest // who started a job
}

func newGates(p *Program, e ports.Env) (ports.Gates, error) {
	on := *e.Config
	f := config.Feature{On: true, Settings: map[string]any{"provider": "builtin"}}
	if v, ok := e.Settings["policy"]; ok { // the only setting of the built-in rules; the others are for the program
		f.Settings["policy"] = v
	}
	on.Features = map[string]config.Feature{"gates": f}
	e.Config = &on
	inner, _, err := ports.One[ports.Gates](e, "gates")
	return &gates{p: p, inner: inner, last: map[string]ports.AuthRequest{}}, err
}

func (g *gates) ask(ctx context.Context, r ports.AuthRequest) ports.Decision {
	in := map[string]string{"actor": r.Actor, "role": r.Role, "action": r.Action}
	for k, v := range map[string]string{"job": r.Job, "requester": r.Requester, "risk_class": r.Class} {
		if v != "" {
			in[k] = v
		}
	}
	var out struct {
		Allow  bool
		Reason string
		Policy string `json:"policy_version"`
	}
	if err := g.p.Call(ctx, "gates", "authorize", Key("authorize", in, time.Now().UnixNano()), in, &out); err != nil {
		return ports.Decision{Reason: "no answer from the external policy: " + err.Error(), Policy: "external"}
	}
	return ports.Decision{Allow: out.Allow, Reason: out.Reason, Policy: out.Policy}
}

func (g *gates) Authorize(r ports.AuthRequest) ports.Decision {
	d := g.inner.Authorize(r)
	if !d.Allow {
		return d
	}
	x := g.ask(context.Background(), r)
	x.Policy = d.Policy + "+" + x.Policy
	if x.Allow && r.Action == "start" {
		g.mu.Lock()
		g.last[r.Job] = r
		g.mu.Unlock()
	}
	return x
}

func (g *gates) Approved(ctx context.Context, t contract.Ticket, p contract.Plan) (ports.Decision, error) {
	d, err := g.inner.Approved(ctx, t, p)
	if err != nil || !d.Allow {
		return d, err
	}
	g.mu.Lock()
	r, ok := g.last[t.Key]
	g.mu.Unlock()
	if !ok {
		return ports.Decision{Reason: "nobody started this job", Policy: d.Policy}, nil
	}
	r.Action, r.Requester, r.Class = "plan", t.Author, p.RiskClass
	x := g.ask(ctx, r)
	x.Policy = d.Policy + "+" + x.Policy
	return x, nil
}

// MayMerge asks again when the factory wants to merge alone. That can be days after the start.
func (g *gates) MayMerge(actor, job, class string) ports.Decision {
	return g.ask(context.Background(), ports.AuthRequest{Actor: actor, Role: "operator", Action: "merge", Job: job, Class: class})
}

func (g *gates) Opened(ctx context.Context, o ports.Opened) (ports.Decision, error) {
	return g.inner.Opened(ctx, o)
}

// ---- model choice

type models struct {
	p *Program
	e ports.Env
}

// Worker takes the image and command for the named harness from the config, because the contract
// only answers which harness and model to use:
//
//	model_choice: { on: true, provider: exec:./choose, harness: { codex: { image: ..., command: [...] } } }
func (x models) Worker(role string) (ports.Worker, error) {
	var out struct{ Harness, Provider, Model string }
	in := map[string]string{"role": role, "job": "any"} // the port does not know the job
	if err := x.p.Call(context.Background(), "model_choice", "resolve", Key("resolve", in, time.Now().UnixNano()), in, &out); err != nil {
		return ports.Worker{}, err
	}
	all, _ := x.e.Settings["harness"].(map[string]any)
	h, _ := all[out.Harness].(map[string]any)
	w := ports.Worker{Model: out.Provider + "/" + out.Model}
	w.Image, _ = h["image"].(string)
	list, _ := h["command"].([]any)
	for _, a := range list {
		w.Command = append(w.Command, fmt.Sprint(a))
	}
	if w.Image == "" || len(w.Command) == 0 {
		return ports.Worker{}, fmt.Errorf("model_choice.harness has no image and command for %q", out.Harness)
	}
	return w, nil
}

// askWay lets the program say what it is, in fields that resolve may carry besides its answer.
func askWay(e ports.Env) (w ports.Way, err error) {
	p, err := New(e)
	if err != nil {
		return w, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // a page waits for it
	defer cancel()
	var out struct {
		Title, About string
		Estimated    bool
		Needs        []string
	}
	in := map[string]string{"role": "writer", "job": "any"}
	if err := p.Call(ctx, "model_choice", "resolve", Key("resolve", in, time.Now().UnixNano()), in, &out); err != nil {
		return w, err
	}
	w = ports.Way{Title: out.Title, About: out.About, Estimated: out.Estimated}
	if len(out.Needs) > 0 {
		w.Needs = func(ports.Env) []string { return out.Needs }
	}
	return w, nil
}

// ---- intake

// intake polls once for each run. Tickets stay in a file, because the cursor moves on and a ticket
// may still wait. A source id never creates a second job.
type intake struct {
	p     *Program
	e     ports.Env
	file  string
	state struct {
		Cursor  string                     `json:"cursor"`
		Tickets map[string]contract.Ticket `json:"tickets"` // by source id
	}
}

var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func newIntake(p *Program, e ports.Env) (ports.Intake, error) {
	x := &intake{p: p, e: e, file: filepath.Join(e.Data, "external-intake.json")}
	b, err := os.ReadFile(x.file)
	if err == nil {
		err = json.Unmarshal(b, &x.state)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if x.state.Tickets == nil {
		x.state.Tickets = map[string]contract.Ticket{}
	}
	return x, err
}

func (x *intake) Workflow(dir string) (map[string]any, error) {
	in := map[string]any{"connection": x.e.Route.From.Connection, "cursor": x.state.Cursor}
	if q := x.e.Route.From.Query; q != "" {
		in["query"] = q
	}
	if l := x.e.Route.From.Labels; len(l) > 0 {
		in["labels"] = l
	}
	var out struct {
		Cursor string
		Events []struct {
			SourceID string `json:"source_id"`
			Ticket   contract.Ticket
		}
	}
	if err := x.p.Call(context.Background(), "intake", "poll", Key("poll", in, time.Now().UnixNano()), in, &out); err != nil {
		return nil, err
	}
	for _, ev := range out.Events {
		problem := ""
		old, seen := x.state.Tickets[ev.SourceID]
		if seen && old.Key != ev.Ticket.Key { // it would be a second job
			continue
		}
		if !validKey.MatchString(ev.Ticket.Key) {
			problem = "the key is not usable as a branch name"
		}
		for _, t := range x.state.Tickets {
			if t.Key == ev.Ticket.Key && !seen { // seen: the ticket was edited
				problem = "another source id has this key"
			}
		}
		for _, l := range x.e.Route.From.Labels {
			if !slices.Contains(ev.Ticket.Labels, l) {
				problem = "the label " + l + " is missing"
			}
		}
		if problem != "" {
			if err := x.e.Record("ticket.refused", "external", map[string]string{"source_id": ev.SourceID, "reason": problem}); err != nil {
				return nil, err
			}
			continue
		}
		x.state.Tickets[ev.SourceID] = ev.Ticket
	}
	x.state.Cursor = out.Cursor
	if err := writeJSON(x.file, x.state); err != nil {
		return nil, err
	}
	issues := []map[string]any{}
	for id, t := range x.state.Tickets {
		issues = append(issues, map[string]any{"id": id, "identifier": t.Key, "title": t.Title, "description": t.Body, "state": "To Do", "labels": t.Labels, "url": t.URL})
	}
	slices.SortFunc(issues, func(a, b map[string]any) int {
		return strings.Compare(a["identifier"].(string), b["identifier"].(string))
	})
	list := filepath.Join(dir, "issues.json")
	if err := writeJSON(list, issues); err != nil {
		return nil, err
	}
	return map[string]any{
		"tracker": map[string]any{"kind": "file", "active_states": []string{"To Do"}, "terminal_states": []string{"Done"}, "handoff_state": "Review"},
		"file":    map[string]any{"path": list},
	}, nil
}

// Ticket has no plan: the contract does not carry one, so the planner writes it.
func (x *intake) Ticket(_ context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	for _, t := range x.state.Tickets {
		if t.Key == issue.Identifier {
			return t, nil, nil
		}
	}
	return contract.Ticket{}, nil, fmt.Errorf("no ticket %s", issue.Identifier)
}

func writeJSON(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// ---- forge

// forge opens, reads and merges through the program. Git itself stays with the router: only it
// pushes, with the token of the connection. Find uses a file, because the contract cannot search.
type forge struct {
	p    *Program
	conn config.Connection
	name string
	git  gitRemote
	file string
	mu   sync.Mutex
}

type gitRemote struct{ url, token, ca string }

func newForge(p *Program, e ports.Env) (ports.Forge, error) {
	name := e.Route.To.Connection
	conn := e.Config.Connections[name]
	token, err := config.Secret(conn.Token)
	if err != nil {
		return nil, err
	}
	if conn.URL == "" {
		return nil, fmt.Errorf("connection %s needs a url", name)
	}
	return &forge{p: p, conn: conn, name: name, git: gitRemote{strings.TrimRight(conn.URL, "/"), token, conn.CAFile},
		file: filepath.Join(e.Data, "external-requests.json")}, nil
}

func (f *forge) Remote(repo string) (string, []string, []string) {
	return remote(f.git, repo)
}

func (f *forge) Base(ctx context.Context, repo string) (string, error) {
	u, env, _ := f.Remote(repo)
	b, err := patch.Git(ctx, os.TempDir(), env, nil, "ls-remote", "--symref", u, "HEAD")
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	name, _, _ := strings.Cut(line, "\t")
	branch, ok := strings.CutPrefix(name, "ref: refs/heads/")
	if !ok {
		return "", fmt.Errorf("%s has no default branch", repo)
	}
	return branch, nil
}

func (f *forge) known() (map[string]ports.Request, error) {
	all := map[string]ports.Request{}
	b, err := os.ReadFile(f.file)
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	return all, json.Unmarshal(b, &all)
}

func (f *forge) Find(_ context.Context, repo, base, branch string) (ports.Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all, err := f.known()
	if err != nil {
		return ports.Request{}, err
	}
	r, ok := all[repo+" "+base+" "+branch]
	if !ok {
		return r, ports.ErrNotFound
	}
	return r, nil
}

func (f *forge) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	ev := in.Evidence
	if ev == nil {
		ev = []contract.Evidence{}
	}
	doc := map[string]any{"connection": f.name, "repo": in.Repo, "base": in.Base, "branch": in.Branch, "title": in.Title, "body": in.Body,
		"patch_sha256": in.PatchSHA256, "evidence": ev}
	if len(in.DependsOn) > 0 {
		doc["depends_on"] = in.DependsOn
	}
	if in.Draft {
		doc["draft"] = true
	}
	var out struct{ ID, URL, Head string }
	// The same key for the same patch: a second try after a crash must not open a second request.
	if err := f.p.Call(ctx, "request", "open", Key("open", in.Repo, in.Branch, in.PatchSHA256), doc, &out); err != nil {
		return ports.Request{}, err
	}
	if u, err := url.Parse(out.URL); err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return ports.Request{}, fmt.Errorf("the external forge returned %q as the address of the request", out.URL)
	}
	r := ports.Request{ID: out.ID, URL: out.URL, Head: out.Head}
	f.mu.Lock()
	defer f.mu.Unlock()
	all, err := f.known()
	if err != nil {
		return r, err
	}
	all[in.Repo+" "+in.Base+" "+in.Branch] = r
	return r, writeJSON(f.file, all)
}

func (f *forge) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	in := map[string]string{"connection": f.name, "repo": repo, "id": id}
	var out struct {
		State, Head, CI string
		Approvals       []string
		CILog           string `json:"ci_log"`
		Conflict        bool
		Base            string
		MergedAt        time.Time `json:"merged_at"`
		MergedBy        string    `json:"merged_by"`
	}
	err := f.p.Call(ctx, "request", "state", Key("state", in, time.Now().UnixNano()), in, &out)
	return ports.RequestState{State: out.State, Head: out.Head, CI: out.CI, Approvals: out.Approvals, CILog: out.CILog,
		Conflict: out.Conflict, Base: out.Base, MergedAt: out.MergedAt, MergedBy: login(out.MergedBy)}, err
}

// login keeps an address out of the log and the panel.
func login(name string) string {
	if strings.Contains(name, "@") {
		return ""
	}
	return name
}

func (f *forge) Merge(ctx context.Context, repo, id, expectedHead string) error {
	in := map[string]string{"connection": f.name, "repo": repo, "id": id, "expected_head": expectedHead}
	var out struct {
		Merged bool
		Reason string
	}
	err := f.p.Call(ctx, "request", "merge", Key("merge", in), in, &out)
	if err == nil && !out.Merged {
		err = ports.Refused(errors.New("not merged: " + out.Reason))
	}
	return err
}
