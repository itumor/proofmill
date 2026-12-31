package router_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/packs"
)

// yard is a forge whose repos are folders, with a tracker, a writer and a sandbox that really runs the checks
// of the pack. Everything else is the factory as it is.
type yard struct {
	t   *testing.T
	dir string

	mu      sync.Mutex
	open    map[string]*ports.RequestState // by branch
	opened  []string                       // branches in their order
	written []string                       // the jobs whose writer ran
	counts  int                            // runs of the test command
	silent  bool                           // the sandbox does not answer to a check
	write   map[string]map[string]string   // what the writer adds for a job, by its key
}

// yards finds the yard of a config by its folder, because a provider gets nothing else.
var yards sync.Map

func init() {
	ports.Register("intake", "yard", func(e ports.Env) (ports.Intake, error) { return yardIntake{yardOf(e)}, nil })
	ports.Register("sandbox", "yard", func(e ports.Env) (ports.Sandbox, error) { return yardBox{yardOf(e)}, nil })
	ports.Register("request", "yard", func(e ports.Env) (ports.Forge, error) { return yardForge{yardOf(e)}, nil })
}

func yardOf(e ports.Env) *yard {
	y, _ := yards.Load(e.Config.Dir)
	return y.(*yard)
}

type yardIntake struct{ *yard }

func (yardIntake) Workflow(string) (map[string]any, error) { return nil, nil }

// Ticket brings its plan along, so no model has to write one.
func (y yardIntake) Ticket(_ context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	plan := &contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: []string{"app.go"}}},
		AcceptanceChecks: []contract.Check{{Name: "one", Command: `grep -q '^func [MT][iw]' app.go`}}}
	return contract.Ticket{Key: i.Identifier, Title: "one", Author: "ann", URL: "file:" + i.Identifier}, plan, nil
}

type yardForge struct{ *yard }

func (yardForge) Base(context.Context, string) (string, error) { return "main", nil }
func (y yardForge) Remote(repo string) (string, []string, []string) {
	return y.repo(repo), nil, nil
}
func (y yardForge) Find(_ context.Context, _, _, branch string) (ports.Request, error) {
	y.mu.Lock()
	defer y.mu.Unlock()
	if s := y.open[branch]; s != nil {
		return ports.Request{ID: branch, URL: "http://forge/" + branch, Head: s.Head}, nil
	}
	return ports.Request{}, ports.ErrNotFound
}
func (y yardForge) Open(_ context.Context, in ports.OpenIn) (ports.Request, error) {
	head := y.git(y.repo(in.Repo), "rev-parse", "refs/heads/"+in.Branch)
	y.mu.Lock()
	defer y.mu.Unlock()
	y.open[in.Branch] = &ports.RequestState{State: "open", Head: head, CI: "none"}
	y.opened = append(y.opened, in.Branch)
	return ports.Request{ID: in.Branch, URL: "http://forge/" + in.Branch, Head: head}, nil
}
func (y yardForge) State(_ context.Context, _, id string) (ports.RequestState, error) {
	y.mu.Lock()
	defer y.mu.Unlock()
	return *y.open[id], nil
}
func (yardForge) Merge(context.Context, string, string, string) error {
	return errors.New("only a person merges here")
}

type yardBox struct{ *yard }

func (yardBox) Ready(context.Context, string) error { return nil }
func (y yardBox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Role == "writer" {
		y.mu.Lock()
		y.written = append(y.written, r.Ticket.Key)
		files := y.write[r.Ticket.Key]
		y.mu.Unlock()
		if err := copyTree(r.Source, r.Result); err != nil {
			return ports.Outcome{}, err
		}
		return ports.Outcome{Usage: contract.Usage{Measured: true}}, lay(r.Result, files)
	}
	if r.Result != "" { // a tool of the pack common, which this machine need not have; it finds nothing
		return ports.Outcome{}, os.MkdirAll(filepath.Join(r.Result, ".proofmill-run", "out"), 0o700)
	}
	y.mu.Lock()
	silent := y.silent
	if strings.Contains(strings.Join(r.Command, " "), "go test") {
		y.counts++
	}
	y.mu.Unlock()
	if silent {
		return ports.Outcome{}, errors.New("the sandbox does not answer")
	}
	c := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: c.ProcessState.ExitCode(), Log: string(out)}, nil
}

// copyTree copies the files of a work tree and leaves out what belongs to git.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(from, name)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		text, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), text, 0o600)
	})
}

func lay(dir string, files map[string]string) error {
	for name, text := range files {
		file := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(text), 0o600)); err != nil {
			return err
		}
	}
	return nil
}

const (
	yardText = `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: http://127.0.0.1:1, token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/app] }
    pack: [./gopack]
    autonomy: auto_now
features:
  intake: { on: true, provider: yard }
  review_agent: { on: false } # it needs a second model
  request: { on: true, provider: yard }
  sandbox: { on: true, provider: yard, image: alpine, command: [sh, work.sh] }
`
	// The pack go without its script, which needs the /tmp of a container for itself.
	yardPack = `name: go
when: [go.mod]
restore: ["*_test.go"]
tests:
  - name: go test
    run: '[ -z "$(find . -name "*.go")" ] || go test -count=1 -v ./...'
    passed: '--- PASS: '
    files: ["*.go"]
`
	yardCode = "package app\n\nfunc Max(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn b\n}\n"
	goodTest = "package app\n\nimport \"testing\"\n\nfunc TestMax(t *testing.T) {\n\tif Max(2, 1) != 2 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"

	setupKey    = "baseline_a-app-go"
	setupBranch = "proofmill/" + setupKey
)

var bareRepo = map[string]string{"go.mod": "module example.com/app\n\ngo 1.21\n", "app.go": yardCode}

func newYard(t *testing.T, repo map[string]string) *yard {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	y := &yard{t: t, dir: t.TempDir(), open: map[string]*ports.RequestState{}, write: map[string]map[string]string{
		setupKey: {"app_test.go": goodTest},
		"T-1":    {"app.go": yardCode + "\nfunc Min(a, b int) int { return -Max(-a, -b) }\n"},
		"T-2":    {"app.go": yardCode + "\nfunc Two() int { return 2 }\n"},
	}}
	yards.Store(y.dir, y)
	y.create("a/app", repo)
	if err := lay(y.dir, map[string]string{"gopack/pack.yaml": yardPack, "tickets/.keep": ""}); err != nil {
		t.Fatal(err)
	}
	return y
}

func (y *yard) repo(name string) string { return filepath.Join(y.dir, name+".git") }

func (y *yard) git(dir string, args ...string) string {
	y.t.Helper()
	c := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		y.t.Errorf("git %q: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (y *yard) create(repo string, files map[string]string) {
	y.t.Helper()
	if err := os.MkdirAll(y.repo(repo), 0o700); err != nil {
		y.t.Fatal(err)
	}
	y.git(y.repo(repo), "init", "--quiet", "--bare", "-b", "main")
	y.commit(repo, files)
}

// commit puts files on the main branch.
func (y *yard) commit(repo string, files map[string]string) {
	y.t.Helper()
	dir := y.t.TempDir()
	y.git(dir, "clone", "--quiet", y.repo(repo), "c")
	dir = filepath.Join(dir, "c")
	if err := lay(dir, files); err != nil {
		y.t.Fatal(err)
	}
	y.git(dir, "add", "-A")
	y.git(dir, "commit", "--quiet", "-m", "one")
	y.git(dir, "push", "--quiet", "origin", "HEAD:refs/heads/main")
}

// end is what a person does with a request.
func (y *yard) end(branch, state string) {
	y.t.Helper()
	if y.open[branch] == nil {
		y.t.Fatal("no request:", branch)
	}
	y.mu.Lock()
	y.open[branch].State = state
	y.mu.Unlock()
	if state == "merged" {
		y.git(y.repo("a/app"), "update-ref", "refs/heads/main", "refs/heads/"+branch)
	}
}

func (y *yard) load(change ...string) *config.Config {
	y.t.Helper()
	file := filepath.Join(y.dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(strings.NewReplacer(change...).Replace(yardText)), 0o600); err != nil {
		y.t.Fatal(err)
	}
	c, err := config.Load(file)
	if err != nil {
		y.t.Fatal(err)
	}
	return c
}

func (y *yard) log() *audit.Log {
	y.t.Helper()
	log, err := audit.Open(filepath.Join(y.dir, "audit.jsonl"))
	if err != nil {
		y.t.Fatal(err)
	}
	return log
}

// run is one run of a factory that knows only what is on the disk, as after a restart. It returns the ends of the
// jobs by their key, those of the setup first, and what the step before the tickets said.
func (y *yard) run(c *config.Config, keys ...string) (map[string]router.Result, error) {
	y.t.Helper()
	r, err := router.New(c, c.Routes[0], y.log(), "test", "operator", filepath.Join(y.dir, "route"))
	if err != nil {
		y.t.Fatal(err)
	}
	said := r.Baseline(y.t.Context(), func() (func(), bool) { return func() {}, true })
	for _, k := range keys {
		r.Do(y.t.Context(), domain.Issue{Identifier: k})
	}
	out := map[string]router.Result{}
	for _, res := range r.Results() {
		out[res.Ticket] = res
	}
	return out, said
}

// good is a run whose first step has nothing to complain about.
func (y *yard) good(c *config.Config, keys ...string) map[string]router.Result {
	y.t.Helper()
	out, err := y.run(c, keys...)
	if err != nil {
		y.t.Error(err)
	}
	return out
}

func (y *yard) made(want ...string) {
	y.t.Helper()
	if !slices.Equal(y.opened, want) {
		y.t.Errorf("requests: %q, want %q", y.opened, want)
	}
}

// details returns what the log says about an action of a job.
func (y *yard) details(action, job string) (out []string) {
	y.t.Helper()
	recs, err := y.log().Records()
	if err != nil {
		y.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action && r.Job == job {
			out = append(out, string(r.Detail))
		}
	}
	return out
}

func (y *yard) waits(got router.Result, parts ...string) {
	y.t.Helper()
	for _, p := range append([]string{"the pack go finds no test on the main branch of a/app"}, parts...) {
		if got.State != "waiting" || !strings.Contains(got.Reason, p) {
			y.t.Errorf("%s: %s %q, want waiting with %q", got.Ticket, got.State, got.Reason, p)
		}
	}
}

func (y *yard) opens(got router.Result) {
	y.t.Helper()
	if got.State != "opened" {
		y.t.Errorf("%s: %s %q, want opened", got.Ticket, got.State, got.Reason)
	}
}

func TestBaselineComesBeforeEveryOtherJob(t *testing.T) {
	y := newYard(t, bareRepo)
	c := y.load()
	got := y.good(c, "T-1", "T-2")
	y.opens(got[setupKey])
	y.waits(got["T-1"], "http://forge/"+setupBranch, "a person merges")
	y.waits(got["T-2"], "http://forge/"+setupBranch)
	y.made(setupBranch)
	if !slices.Equal(y.written, []string{setupKey}) {
		t.Errorf("a ticket did not wait: %q", y.written)
	}
	if files := y.git(y.repo("a/app"), "diff", "--name-only", "main", setupBranch); files != "app_test.go" {
		t.Errorf("the setup changes %q", files)
	}
	// Nothing at the level auto_now may merge it, so no sweep hears of it.
	if d := y.details("autonomy.opened", setupKey); len(d) != 0 {
		t.Errorf("a machine has a say: %s", d)
	}
	if g := strings.Join(y.details("gate.merge", setupKey), " "); !strings.Contains(g, "a person merges") {
		t.Errorf("the gate says %q", g)
	}
	y.end(setupBranch, "merged")
	got = y.good(c, "T-1", "T-2")
	y.opens(got["T-1"])
	y.opens(got["T-2"])
	y.made(setupBranch, "proofmill/T-1", "proofmill/T-2")
}

func TestAfterTheBaselineAChangeIsGreen(t *testing.T) {
	green := func(y *yard) (bool, string) {
		t.Helper()
		var d struct {
			Green bool
			Why   string
		}
		list := y.details("autonomy.opened", "T-1")
		if len(list) != 1 {
			t.Fatalf("%q", list)
		}
		if err := json.Unmarshal([]byte(list[0]), &d); err != nil {
			t.Fatal(err)
		}
		return d.Green, d.Why
	}
	y := newYard(t, bareRepo)
	y.good(y.load())
	y.end(setupBranch, "merged")
	y.opens(y.good(y.load(), "T-1")["T-1"])
	if ok, why := green(y); !ok {
		t.Errorf("after the setup: %s", why)
	}
	// Control: the same change in the same repo, without the step.
	y = newYard(t, bareRepo)
	y.opens(y.good(y.load("pack:", "baseline_test: false\n    pack:"), "T-1")["T-1"])
	if ok, why := green(y); ok || !strings.Contains(why, "skipped") {
		t.Errorf("without a test: %v %q", ok, why)
	}
}

func TestARepoWithTestsGetsNoBaseline(t *testing.T) {
	with := maps.Clone(bareRepo)
	with["app_test.go"] = goodTest
	broken := maps.Clone(bareRepo)
	broken["app_test.go"] = "package app\n\nfunc {\n"
	for name, repo := range map[string]map[string]string{
		"it has a test": with, "its command fails": broken, "no pack fits": {"app.go": yardCode},
	} {
		t.Run(name, func(t *testing.T) {
			y := newYard(t, repo)
			if got := y.good(y.load(), "T-1"); got["T-1"].State == "waiting" || len(got) != 1 {
				t.Errorf("%+v", got)
			}
			if len(y.details("baseline.measured", "")) != 1 {
				t.Error("nobody looked")
			}
			counts := y.counts
			y.good(y.load())
			if y.counts != counts {
				t.Error("a known project is counted again")
			}
			if y.open[setupBranch] != nil {
				t.Error("a setup request")
			}
		})
	}
	t.Run("it had a request before", func(t *testing.T) {
		y := newYard(t, bareRepo)
		if _, err := y.log().Append("test", "request.state", "T-0", map[string]string{"repo": "a/app", "state": "merged"}); err != nil {
			t.Fatal(err)
		}
		y.opens(y.good(y.load(), "T-1")["T-1"])
		y.made("proofmill/T-1")
		if len(y.details("baseline.measured", "")) != 0 {
			t.Error("an old project is counted")
		}
	})
}

func TestARestartMakesNoSecondBaseline(t *testing.T) {
	y := newYard(t, bareRepo)
	c := y.load()
	y.good(c, "T-1")
	counts := y.counts
	for range 2 {
		got := y.good(c, "T-1")
		if len(got) != 1 {
			t.Errorf("%+v", got)
		}
		y.waits(got["T-1"], "http://forge/"+setupBranch)
	}
	if y.counts != counts {
		t.Error("the same commit is counted again")
	}
	y.end(setupBranch, "closed")
	for range 2 {
		y.waits(y.good(c, "T-1")["T-1"], "closed without a merge", "add a test", "baseline_test: false")
	}
	y.made(setupBranch)
	if !slices.Equal(y.written, []string{setupKey}) {
		t.Errorf("writers: %q", y.written)
	}
	if n := len(y.details("job.waiting", "T-1")); n > 3 { // one for each reason, and none for each run
		t.Errorf("%d ends in the log", n)
	}
	// The first way out: a person adds a test.
	y.commit("a/app", map[string]string{"max_test.go": goodTest})
	y.opens(y.good(c, "T-1")["T-1"])
	y.made(setupBranch, "proofmill/T-1")
}

// The setting must not make new work out of finished work either.
func TestWithoutTheBaselineStepNothingWaits(t *testing.T) {
	y := newYard(t, bareRepo)
	off := y.load("pack:", "baseline_test: false\n    pack:")
	y.opens(y.good(off, "T-1")["T-1"])
	y.made("proofmill/T-1")
	if len(y.details("baseline.measured", "")) != 0 {
		t.Error("it looked all the same")
	}

	y = newYard(t, bareRepo)
	y.good(y.load(), "T-1")
	y.end(setupBranch, "closed")
	off = y.load("pack:", "baseline_test: false\n    pack:")
	y.opens(y.good(off, "T-1")["T-1"]) // the second way out
	y.end("proofmill/T-1", "merged")
	if got := y.good(y.load("pack:", "baseline_test: true\n    pack:"), "T-1")["T-1"]; !strings.HasPrefix(got.Reason, "done before") {
		t.Errorf("the switch made finished work new: %+v", got)
	}
	y.made(setupBranch, "proofmill/T-1")

	y = newYard(t, bareRepo) // a project at the level observe opens nothing at all
	if got := y.good(y.load("auto_now", "observe"), "T-1"); got["T-1"].State == "waiting" || len(got) != 1 {
		t.Errorf("%+v", got)
	}
	y.made()
}

func TestASetupThatCannotFailOpensNothing(t *testing.T) {
	y := newYard(t, bareRepo)
	y.write[setupKey] = map[string]string{"app_test.go": "package app\n\nimport \"testing\"\n\nfunc TestMax(t *testing.T) { Max(2, 1) }\n"}
	got := y.good(y.load(), "T-1")
	if s := got[setupKey]; s.State != "refused" || !strings.Contains(s.Reason, "cannot fail") {
		t.Errorf("%+v", s)
	}
	y.waits(got["T-1"], setupKey, "read its reason", "baseline_test: false")
	y.made()
}

func TestWhenNobodyCanCountTheJobsGoOn(t *testing.T) {
	y := newYard(t, bareRepo)
	y.silent = true
	got, err := y.run(y.load(), "T-1")
	if err == nil || !strings.Contains(err.Error(), "a/app") || got["T-1"].State == "waiting" {
		t.Errorf("%v %+v", err, got)
	}
	y.silent = false
	y.waits(y.good(y.load(), "T-2")["T-2"])
}

func TestTwoReposGetOneSetupEach(t *testing.T) {
	y := newYard(t, bareRepo)
	y.create("a/lib", bareRepo)
	y.write["baseline_a-lib-go"] = map[string]string{"lib_test.go": goodTest}
	got := y.good(y.load("[a/app]", "[a/app, a/lib]"), "T-1")
	y.made(setupBranch, "proofmill/baseline_a-lib-go")
	y.waits(got["T-1"], "a/lib")
	y.end(setupBranch, "merged")
	if got := y.good(y.load("[a/app]", "[a/app, a/lib]"), "T-1")["T-1"]; got.State != "waiting" || strings.Contains(got.Reason, "a/app") {
		t.Errorf("%+v", got)
	}
}

// The plan of the setup has to pass the planner and hold the usual test file of each pack that counts tests.
func TestTheSetupFitsEveryPack(t *testing.T) {
	for name, file := range map[string]string{"go": "a/b/x_test.go", "node": "src/a.test.ts", "python": "tests/test_a.py"} {
		t.Run(name, func(t *testing.T) {
			list, err := packs.Load("", []string{name})
			if err != nil {
				t.Fatal(err)
			}
			real := list[slices.IndexFunc(list, func(p packs.Pack) bool { return p.Name == name })]
			// The pack with its own patterns, and a command that needs no tool of the language.
			pack, err := json.Marshal(map[string]any{"name": name, "restore": real.Restore, "tests": []any{map[string]any{"name": "look", "passed": "^ok ", "files": real.Tests[0].Files,
				"run": "[ ! -e " + file + " ] || { grep -q yes app.txt && echo 'ok 1'; }"}}})
			if err != nil {
				t.Fatal(err)
			}
			y := newYard(t, map[string]string{"app.txt": "yes\n"})
			key := "baseline_a-app-" + name
			y.write[key] = map[string]string{file: "a test\n"}
			if err := lay(y.dir, map[string]string{"gopack/pack.yaml": string(pack)}); err != nil {
				t.Fatal(err)
			}
			got := y.good(y.load())
			// The person has to look, because this command names no failed test.
			y.opens(got[key])
			y.made("proofmill/" + key)
		})
	}
}
