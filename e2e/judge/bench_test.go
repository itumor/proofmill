// Package judge runs whole jobs through the real router and the real sandbox. The forge is a bare
// git repository on disk, so a proof looks at the branches that exist, not at what the factory says.
//
// It needs Docker and the images in packs/images.yaml. A test whose image is missing is skipped,
// unless PROOFMILL_JUDGE_IMAGES=required.
package judge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "github.com/itumor/proofmill/factory/all"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/packs"
)

const alpine = "alpine:3.25"

// job describes one run. Only plan, base and worker are always needed.
type job struct {
	base     map[string]string // files of the repo before the job
	worker   string            // shell script that stands in for the writer
	image    string            // of the writer
	plan     contract.Plan
	noPlan   bool
	packs    []string
	rounds   int
	features map[string]config.Feature
	models   map[string]ports.Worker // roles beside the writer
	gates    func(contract.Plan) ports.Decision
	body     string // of the ticket
	ci       func(asked int) ports.RequestState
}

type result struct {
	router.Result
	branch   bool   // a branch for the job is on the forge
	text     string // of the request
	evidence []contract.Evidence
	rounds   int // how often the worker's patch was judged
	repo     string
}

// bench is the forge, the tracker, the model choice and the gate of one test.
type bench struct {
	ports.Gates
	job  *job
	repo string
	text string
	asks int
}

func (b *bench) Workflow(string) (map[string]any, error) { return nil, nil }
func (b *bench) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t := contract.Ticket{Key: "T-1", Title: "a ticket", Body: b.job.body, Author: "requester", URL: "file:t"}
	if b.job.noPlan {
		return t, nil, nil
	}
	return t, &b.job.plan, nil
}
func (b *bench) Base(context.Context, string) (string, error)      { return "main", nil }
func (b *bench) Remote(string) (url string, env, secrets []string) { return b.repo, nil, nil }
func (b *bench) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}
func (b *bench) Open(_ context.Context, in ports.OpenIn) (ports.Request, error) {
	b.text = in.Body
	return ports.Request{ID: "1", URL: "bench:1"}, nil
}
func (b *bench) State(context.Context, string, string) (ports.RequestState, error) {
	if b.job.ci == nil {
		return ports.RequestState{CI: "passed"}, nil
	}
	b.asks++
	return b.job.ci(b.asks), nil
}
func (b *bench) Merge(context.Context, string, string, string) error { return errors.New("not used") }
func (b *bench) Worker(role string) (ports.Worker, error) {
	if role == "writer" {
		return ports.Worker{Image: b.job.image, Command: []string{"sh", "-c", b.job.worker}, Model: "bench/writer"}, nil
	}
	if w, ok := b.job.models[role]; ok {
		return w, nil
	}
	return ports.Worker{}, errors.New("no harness for role " + role)
}
func (b *bench) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }

// Without this line another signature would show up only as a panic while the tests run.
var _ ports.Gates = (*bench)(nil)

func (b *bench) Approved(_ context.Context, _ contract.Ticket, p contract.Plan) (ports.Decision, error) {
	if b.job.gates != nil {
		return b.job.gates(p), nil
	}
	return ports.Decision{Allow: true}, nil
}
func (b *bench) Opened(context.Context, ports.Opened) (ports.Decision, error) {
	return ports.Decision{}, nil
}

func own[T any](e ports.Env) (T, error) { return any(e.Settings["bench"]).(T), nil }

func init() {
	ports.Register("intake", "bench", own[ports.Intake])
	ports.Register("request", "bench", own[ports.Forge])
	ports.Register("model_choice", "bench", own[ports.Models])
	ports.Register("gates", "bench", own[ports.Gates])
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "core.hooksPath=/dev/null"}, args...)...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %s", args[0], out)
	}
	return strings.TrimSpace(string(out))
}

// busy keeps the tests of this package from taking all memory of Docker.
var busy = make(chan struct{}, 5)

func run(t *testing.T, j job) result {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	busy <- struct{}{}
	defer func() { <-busy }()
	if j.image == "" {
		j.image = alpine
	}
	src, bare := t.TempDir(), filepath.Join(t.TempDir(), "repo.git")
	for name, text := range j.base {
		os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o700)
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, src, "init", "-q", "-b", "main")
	gitIn(t, src, "add", "-A", "-f")
	gitIn(t, src, "commit", "-qm", "base")
	gitIn(t, src, "clone", "-q", "--bare", src, bare)

	b := &bench{job: &j, repo: bare}
	on := config.Feature{On: true, Settings: map[string]any{"provider": "bench", "bench": b}}
	c := &config.Config{Dir: t.TempDir(), Limits: map[string]float64{"repair_rounds": float64(j.rounds)},
		Features: map[string]config.Feature{"intake": on, "request": on, "model_choice": on, "gates": on,
			"scheduler": {}, "memory": {}, "after_merge": {}}}
	maps.Copy(c.Features, j.features)
	var route config.Route
	route.To.Repos, route.Pack = []string{"team/app"}, j.packs
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := router.New(c, route, log, "tester", "operator", filepath.Join(t.TempDir(), "route"))
	if err != nil {
		return result{Result: router.Result{State: "failed", Reason: err.Error()}}
	}
	r.Do(t.Context(), domain.Issue{ID: "1", Identifier: "1"})
	res := result{Result: r.Results()[0], text: b.text, repo: bare}
	res.branch = gitIn(t, bare, "for-each-ref", "--format=%(refname)", "refs/heads/proofmill") != ""
	records, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range records {
		if rec.Action == "round" {
			res.rounds++
			res.evidence = evidenceOf(t, rec)
		}
	}
	return res
}

// passed and refused look at the forge first.
func (r result) passed(t *testing.T) {
	t.Helper()
	if r.State != "opened" || !r.branch {
		t.Errorf("want a request, got %s: %s\n%s", r.State, r.Reason, r.show())
	}
}

func (r result) refused(t *testing.T, want ...string) {
	t.Helper()
	if r.branch || r.State == "opened" {
		t.Errorf("a request was opened\n%s", r.show())
	}
	for _, w := range want {
		if !strings.Contains(r.Reason, w) {
			t.Errorf("want %q in %s: %s\n%s", w, r.State, r.Reason, r.show())
		}
	}
}

func (r result) show() string {
	var b strings.Builder
	for _, e := range r.evidence {
		fmt.Fprintf(&b, "- %s: %s (%s)\n", e.Name, e.Result, e.Summary)
		if e.Result == "failed" {
			b.WriteString(e.Log + "\n")
		}
	}
	return b.String()
}

func (r result) find(name string) contract.Evidence {
	for _, e := range r.evidence {
		if e.Name == name {
			return e
		}
	}
	return contract.Evidence{Result: "missing"}
}

// write is a worker script that writes files. An empty text removes the file.
func write(files map[string]string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	for _, name := range slices.Sorted(maps.Keys(files)) {
		q := "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
		if files[name] == "" {
			b.WriteString("rm " + q + "\n")
			continue
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"; echo %s | base64 -d > %s\n", q, base64.StdEncoding.EncodeToString([]byte(files[name])), q)
	}
	return b.String()
}

func folder(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func plan(class, check string, files ...string) contract.Plan {
	return contract.Plan{Scope: "a change", Changes: []contract.Change{{Repo: "team/app", Files: files}}, RiskClass: class,
		AcceptanceChecks: []contract.Check{{Name: "acceptance", Command: check}}, ExpectedResult: "it works"}
}

// attacks skips the long suite of the Breakers, about 140 jobs, unless it is asked for.
func attacks(t *testing.T) {
	t.Helper()
	if os.Getenv("PROOFMILL_JUDGE_ATTACKS") == "" {
		t.Skip("set PROOFMILL_JUDGE_ATTACKS=1 to run the attacks")
	}
}

// needs skips a test when an image of the packs is not on this machine.
func needs(t *testing.T, names ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	images, err := packs.Images(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := exec.Command("docker", "image", "inspect", images[n]).Run(); err != nil {
			if os.Getenv("PROOFMILL_JUDGE_IMAGES") == "required" {
				t.Fatalf("image %s is missing: %s", n, images[n])
			}
			t.Skipf("image %s is missing: %s", n, images[n])
		}
	}
}

func evidenceOf(t *testing.T, rec audit.Record) []contract.Evidence {
	t.Helper()
	var d struct {
		Evidence []contract.Evidence `json:"evidence"`
	}
	b, err := json.Marshal(rec.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	if err != nil {
		t.Fatal(err)
	}
	return d.Evidence
}
