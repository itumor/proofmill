package router

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// twins is a factory for a job in two repos. Its forge is two bare repos on disk.
type twins struct {
	ports.Intake
	ports.Forge
	ports.Models
	dir    string
	web    string // what the writer puts into api of web
	wrote  int
	opened []ports.OpenIn
}

func (*twins) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: "T-1", Title: "one", Author: "ann", URL: "file:1"}, nil, nil
}
func (*twins) Worker(string) (ports.Worker, error)          { return ports.Worker{Image: "i"}, nil }
func (*twins) Base(context.Context, string) (string, error) { return "main", nil }
func (w *twins) Remote(repo string) (string, []string, []string) {
	return filepath.Join(w.dir, filepath.Base(repo)+".git"), nil, nil
}
func (w *twins) Find(_ context.Context, repo, _, _ string) (ports.Request, error) {
	for _, o := range w.opened {
		if o.Repo == repo {
			return ports.Request{ID: "1", URL: "forge:" + repo}, nil
		}
	}
	return ports.Request{}, ports.ErrNotFound
}
func (w *twins) Open(_ context.Context, in ports.OpenIn) (ports.Request, error) {
	w.opened = append(w.opened, in)
	return ports.Request{ID: "1", URL: "forge:" + in.Repo}, nil
}
func (*twins) State(context.Context, string, string) (ports.RequestState, error) {
	return ports.RequestState{State: "open", CI: "none"}, nil
}

// shop is the sandbox: it writes the change, and it runs the command of a check in its tree.
type shop struct {
	ports.Sandbox
	w *twins
}

func (s shop) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Result != "" {
		s.w.wrote++
		text := "two\n"
		if r.Repo == "team/web" {
			text = s.w.web
		}
		return ports.Outcome{Usage: contract.Usage{Measured: true}}, os.WriteFile(filepath.Join(r.Result, "api"), []byte(text), 0o600)
	}
	c := exec.CommandContext(ctx, "sh", "-c", r.Command[4]) // behind sh, -c, the wrapper and its name
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return ports.Outcome{ExitCode: exit.ExitCode(), Log: string(out) + "\n" + r.Command[6] + " 0\n"}, nil // as the wrapper does
	}
	return ports.Outcome{Log: string(out)}, err
}

// alone is a provider of tests that knows only one repo.
type alone struct{}

func (alone) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	return []contract.Evidence{{Name: "c", Result: "passed"}}, contract.Usage{}, nil
}

func TestReposTogether(t *testing.T) {
	for name, c := range map[string]struct {
		web      string
		together bool
		request  bool
		provider ports.Check // empty: the real one
		state    string
		reason   string // the begin of it
		line     string // of proofmill results
		opened   int
		wrote    int
	}{
		"both fit": {web: "two\n", together: true, request: true, state: "opened", opened: 2, wrote: 2},
		"web does not fit": {web: "three\n", together: true, request: true, state: "refused", wrote: 2,
			reason: `refused: check "plan of team/web: fits" failed with exit code 1`, line: "stopped at Checks, because a check of team/web did not pass"},
		"without requests": {web: "three\n", together: true, state: "refused", wrote: 2,
			reason: `refused: check "plan of team/web: fits" failed with `, line: "stopped at Checks, because a check of team/web did not pass"},
		"another provider": {web: "two\n", together: true, request: true, provider: alone{}, state: "refused",
			reason: "refused: features.tests.together is on, and the provider builtin of tests cannot"},
		"switched off": {web: "two\n", request: true, state: "refused", wrote: 2, // web alone does not see app
			reason: `refused: check "plan: fits" failed with `, line: "stopped at Checks, because a check did not pass"},
	} {
		t.Run(name, func(t *testing.T) {
			w := &twins{dir: t.TempDir(), web: c.web}
			for _, repo := range []string{"app", "web"} {
				src := filepath.Join(w.dir, repo)
				if err := errors.Join(os.Mkdir(src, 0o700), os.WriteFile(filepath.Join(src, "api"), []byte("one "+repo+"\n"), 0o600)); err != nil {
					t.Fatal(err)
				}
				for _, args := range [][]string{{"init", "-q", "-b", "main", src}, {"-C", src, "add", "-A"},
					{"-C", src, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "-m", "one"}, {"clone", "-q", "--bare", src, src + ".git"}} {
					if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
						t.Fatal(err, string(out))
					}
				}
			}
			log, err := audit.Open(filepath.Join(w.dir, "audit.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			book, err := ledger.Open(filepath.Join(w.dir, "route"))
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Limits: config.Limits{"repair_rounds": 0}, Features: map[string]config.Feature{"request": {On: c.request},
				"tests": {On: true, Settings: map[string]any{"together": c.together}}}}
			r := &Router{cfg: cfg, log: log, actor: "test", Intake: w, gates: yes{}, forge: w, ledger: book, models: w, sandbox: shop{w: w}, writer: shop{w: w}, data: w.dir,
				planner: given{contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r",
					Changes: []contract.Change{{Repo: "team/web", Files: []string{"api"}}, {Repo: "team/app", Files: []string{"api"}}},
					AcceptanceChecks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"},
						{Name: "fits", Command: "cmp api ../app/api", Repo: "team/web"}}}}}
			r.route.To.Repos, r.route.To.Order = []string{"team/web", "team/app"}, []string{"team/app", "team/web"}
			cfg.Routes = []config.Route{r.route}
			if r.tests = []ports.Check{c.provider}; c.provider == nil {
				if r.tests, err = ports.Get[ports.Check](ports.Env{Config: cfg, Route: r.route}, "tests"); err != nil || len(r.tests) != 1 {
					t.Fatal(r.tests, err)
				}
			}
			r.checks = r.tests

			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			got := r.Results()[0]
			if got.State != c.state || !strings.HasPrefix(got.Reason, c.reason) || len(w.opened) != c.opened || len(got.Requests) != c.opened || w.wrote != c.wrote {
				t.Fatalf("%+v, %d opened, %d runs of the writer", got, len(w.opened), w.wrote)
			}
			for _, repo := range []string{"app", "web"} {
				pushed := exec.Command("git", "-C", filepath.Join(w.dir, repo+".git"), "rev-parse", "--verify", "-q", "refs/heads/proofmill/T-1").Run() == nil
				if pushed != (c.opened > 0) {
					t.Errorf("a branch in %s: %v", repo, pushed)
				}
			}
			recs, err := log.Records()
			if err != nil {
				t.Fatal(err)
			}
			if c.line != "" {
				if jobs := results.Of(recs, cfg, time.Now()); len(jobs) != 1 || jobs[0].Line() != c.line {
					t.Errorf("the results say %q", jobs[0].Line())
				}
			}
			for i, o := range w.opened {
				repo := []string{"team/app", "team/web"}[i]
				if o.Repo != repo || strings.HasSuffix(o.Body, "\nMerge first: forge:team/app\n") != (i == 1) {
					t.Errorf("request %d is for %s:\n%s", i, o.Repo, o.Body)
				}
				if n := len(slices.DeleteFunc(slices.Clone(o.Evidence), func(e contract.Evidence) bool { return !strings.HasPrefix(e.Name, "plan of "+repo+": ") })); n != 1 || !strings.Contains(o.Body, "plan of "+repo+": ") {
					t.Errorf("%s has the evidence %+v", repo, o.Evidence)
				}
			}
		})
	}
}
