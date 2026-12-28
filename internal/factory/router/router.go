// Package router takes one ticket through plan, sandbox, checks and request.
package router

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	proofmill "github.com/sortie-ai/sortie"
	"github.com/sortie-ai/sortie/internal/factory/audit"
	"github.com/sortie-ai/sortie/internal/factory/config"
	"github.com/sortie-ai/sortie/internal/factory/contract"
	"github.com/sortie-ai/sortie/internal/factory/forge"
	"github.com/sortie-ai/sortie/internal/factory/gates"
	"github.com/sortie-ai/sortie/internal/factory/patch"
	"github.com/sortie-ai/sortie/internal/factory/sandbox"
)

// ticketFile is the format of one file in a connection of type file.
type ticketFile struct {
	Key    string   `yaml:"key"`
	Title  string   `yaml:"title"`
	Body   string   `yaml:"body"`
	Author string   `yaml:"author"`
	Labels []string `yaml:"labels"`
	Plan   struct {
		Scope            string           `yaml:"scope"`
		Files            []string         `yaml:"files"`
		RiskClass        string           `yaml:"risk_class"`
		AcceptanceChecks []contract.Check `yaml:"acceptance_checks"`
		ExpectedResult   string           `yaml:"expected_result"`
	} `yaml:"plan"`
}

type Result struct {
	Ticket string `json:"ticket"`
	State  string `json:"state"` // opened, exists, planned, checked, refused, failed
	URL    string `json:"url,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type Router struct {
	Config *config.Config
	Audit  *audit.Log
	Actor  string
	Role   string
}

var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Run handles every ticket of every route once.
func (r *Router) Run(ctx context.Context) ([]Result, error) {
	var out []Result
	for _, route := range r.Config.Routes {
		dir := r.Config.Connections[route.From.Connection].Path
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(r.Config.Dir, dir)
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
		if err != nil {
			return out, err
		}
		for _, f := range files {
			t, err := readTicket(f)
			if err != nil {
				out = append(out, Result{Ticket: filepath.Base(f), State: "refused", Reason: err.Error()})
				continue
			}
			if !hasAll(t.Labels, route.From.Labels) {
				continue
			}
			res := r.job(ctx, route, t, f)
			if _, err := r.Audit.Append(r.Actor, "job."+res.State, t.Key, res); err != nil {
				return out, err // without a record, no more work
			}
			out = append(out, res)
		}
	}
	return out, nil
}

func hasAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

func readTicket(file string) (ticketFile, error) {
	var t ticketFile
	b, err := os.ReadFile(file)
	if err != nil {
		return t, err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return t, err
	}
	if !validKey.MatchString(t.Key) {
		return t, fmt.Errorf("ticket key %q is not usable as a branch name", t.Key)
	}
	return t, nil
}

func (r *Router) job(ctx context.Context, route config.Route, tf ticketFile, file string) Result {
	res := Result{Ticket: tf.Key}
	end := func(state string, err error) Result {
		res.State = state
		if err != nil {
			res.Reason = err.Error()
		}
		return res
	}
	repo := route.To.Repos[0]
	ticket := contract.Ticket{Key: tf.Key, Title: tf.Title, Body: tf.Body, Author: tf.Author, URL: "file:" + filepath.Base(file), Labels: tf.Labels}

	ok, why := gates.Authorize(gates.Request{Actor: r.Actor, Role: r.Role, Action: "start"})
	if _, err := r.Audit.Append(r.Actor, "gate", tf.Key, map[string]any{"action": "start", "allow": ok, "reason": why, "policy": gates.PolicyVersion}); err != nil {
		return end("failed", err)
	}
	if !ok {
		return end("refused", errors.New(why))
	}

	// Plan. ponytail: the plan is written in the ticket; a model writes it once the Judge workstream lands.
	if !r.Config.Feature("plan").On {
		return end("refused", errors.New("feature plan is off, and nothing runs without a plan"))
	}
	plan := contract.Plan{Scope: tf.Plan.Scope, Changes: []contract.Change{{Repo: repo, Files: tf.Plan.Files}},
		RiskClass: tf.Plan.RiskClass, AcceptanceChecks: tf.Plan.AcceptanceChecks, ExpectedResult: tf.Plan.ExpectedResult}
	if err := contract.ValidatePlan(plan); err != nil {
		return end("refused", err)
	}
	if _, err := r.Audit.Append(r.Actor, "plan", tf.Key, plan); err != nil {
		return end("failed", err)
	}
	if route.Level(plan.RiskClass, r.Config.Protected()) == "observe" {
		return end("planned", nil)
	}

	conn := r.Config.Connections[route.To.Connection]
	token, err := config.Secret(conn.Token)
	if err != nil {
		return end("failed", err)
	}
	g, err := forge.NewGitea(conn.URL, token, conn.CAFile)
	if err != nil {
		return end("failed", err)
	}
	known := []string{token, base64.StdEncoding.EncodeToString([]byte("proofmill:" + token))}
	base, err := g.CanPush(ctx, repo)
	if err != nil {
		return end("failed", err)
	}
	branch := proofmill.Name + "/" + tf.Key
	if old, err := g.Find(ctx, repo, base, branch); err == nil {
		res.URL = old.URL
		return end("exists", nil)
	} else if !errors.Is(err, forge.ErrNotFound) {
		return end("failed", err)
	}

	tmp, err := os.MkdirTemp("", "proofmill-job-")
	if err != nil {
		return end("failed", err)
	}
	defer os.RemoveAll(tmp)
	clone, result := filepath.Join(tmp, "clone"), filepath.Join(tmp, "result")
	if err := os.Mkdir(result, 0o700); err != nil {
		return end("failed", err)
	}
	if _, err := patch.Git(ctx, tmp, g.GitEnv(), nil, "clone", "--quiet", "--depth", "1", "--no-tags", "--branch", base, "--", g.CloneURL(repo), clone); err != nil {
		return end("failed", err)
	}

	// Write.
	sb := r.Config.Feature("sandbox")
	limits := contract.Limits{CPU: 1, MemoryMB: 1024, TimeoutS: 600}
	work := sandbox.Run{Image: sb.Image, Source: clone, Plan: plan, Ticket: ticket, Command: sb.Command, Limits: limits, Result: result}
	o, err := sandbox.Docker(ctx, work)
	if err == nil && o.ExitCode != 0 {
		err = fmt.Errorf("the worker ended with exit code %d", o.ExitCode)
	}
	if err != nil {
		return end("failed", err)
	}

	// Check. The router computes the patch and applies it to its own clean clone.
	p, err := patch.Diff(ctx, clone, result)
	if err != nil {
		return end("failed", err)
	}
	files, err := patch.Apply(ctx, clone, p, tf.Plan.Files, known)
	if err != nil {
		return end("refused", err)
	}
	if c := patch.Class(files); c != "" && c != plan.RiskClass {
		return end("refused", fmt.Errorf("refused: the change belongs to class %s, the plan says %s", c, plan.RiskClass))
	}
	sum := patch.Sum(p)
	evidence := []contract.Evidence{{Name: "patch", Result: "passed", Summary: fmt.Sprintf("%d files in scope, no secret found, within size limits", len(files))}}

	// Test in a fresh sandbox, so that the writer's word is not the proof.
	for _, c := range plan.AcceptanceChecks {
		e := contract.Evidence{Name: c.Name, Result: "skipped", Summary: "feature tests is off"}
		if r.Config.Feature("tests").On {
			o, err := sandbox.Docker(ctx, sandbox.Run{Image: sb.Image, Source: clone, Plan: plan, Ticket: ticket,
				Command: []string{"sh", "-c", c.Command}, Limits: limits})
			e.Result, e.Summary, e.Log = "passed", "exit code 0", o.Log
			if err != nil || o.ExitCode != 0 {
				e.Result, e.Summary = "failed", fmt.Sprintf("exit code %d", o.ExitCode)
			}
			if kind := patch.FindSecret([]byte(e.Log), known); kind != "" {
				e.Log = "[withheld: the log contains a " + kind + "]"
			}
		}
		evidence = append(evidence, e)
	}
	rec, err := r.Audit.Append(r.Actor, "evidence", tf.Key, map[string]any{"patch_sha256": sum, "files": files, "evidence": evidence})
	if err != nil {
		return end("failed", err)
	}
	for _, e := range evidence {
		if e.Result == "failed" {
			return end("refused", fmt.Errorf("refused: check %q failed with %s", e.Name, e.Summary))
		}
	}
	if !r.Config.Feature("request").On {
		return end("checked", errors.New("feature request is off, so nothing was pushed"))
	}

	// Publish. ponytail: a crash between push and open leaves a branch that blocks the next run;
	// the scheduler with its leases (feature 3) picks that up.
	title, text := tf.Key+": "+oneLine(tf.Title), body(ticket, plan, evidence, sum, rec)
	if kind := patch.FindSecret([]byte(title+"\n"+text), known); kind != "" {
		return end("refused", fmt.Errorf("refused: the ticket or plan contains a %s", kind))
	}
	id := []string{"GIT_AUTHOR_NAME=" + proofmill.Name, "GIT_AUTHOR_EMAIL=proofmill@localhost",
		"GIT_COMMITTER_NAME=" + proofmill.Name, "GIT_COMMITTER_EMAIL=proofmill@localhost"}
	if _, err := patch.Git(ctx, clone, id, []byte(title+"\n"), "commit", "--quiet", "--no-verify", "-F", "-"); err != nil {
		return end("failed", err)
	}
	if _, err := patch.Git(ctx, clone, g.GitEnv(), nil, "push", "--quiet", g.CloneURL(repo), "HEAD:refs/heads/"+branch); err != nil {
		return end("failed", err)
	}
	req, err := g.Open(ctx, repo, base, branch, title, text)
	if err != nil {
		return end("failed", err)
	}
	res.URL = req.URL
	return end("opened", nil)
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

func body(t contract.Ticket, p contract.Plan, ev []contract.Evidence, sum string, rec audit.Record) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Opened by %s. A person merges.\n\n**Ticket and plan**\n\n", proofmill.Name)
	b.WriteString(fence(fmt.Sprintf("Ticket:   %s (%s)\nScope:    %s\nFiles:    %s\nRisk:     %s\nExpected: %s",
		t.Key, t.URL, oneLine(p.Scope), strings.Join(p.Changes[0].Files, ", "), p.RiskClass, oneLine(p.ExpectedResult))))
	b.WriteString("\n**Evidence**\n\n")
	for _, e := range ev {
		s := fmt.Sprintf("%s: %s (%s)", oneLine(e.Name), e.Result, e.Summary)
		if e.Log != "" {
			s += "\n" + e.Log
		}
		b.WriteString(fence(s) + "\n")
	}
	fmt.Fprintf(&b, "Patch SHA-256: `%s`\nAudit record: %d, `%s`\n", sum, rec.Seq, rec.Hash)
	return b.String()
}
