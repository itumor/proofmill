package checks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// local runs the command of a check in its tree, without a container.
type local struct {
	ports.Sandbox
	mu   sync.Mutex
	seen []string // the commands
}

func (l *local) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	at := slices.Index(r.Command, wrap)
	command, word := r.Command[at+2], r.Command[at+4]
	l.mu.Lock()
	l.seen = append(l.seen, command)
	l.mu.Unlock()
	c := exec.CommandContext(ctx, "sh", "-c", command)
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return ports.Outcome{ExitCode: exit.ExitCode(), Log: string(out) + "\n" + word + " 0\n"}, nil
	}
	return ports.Outcome{Log: string(out)}, err
}

// patched is a clone with a staged change, as the router hands it over.
func patched(t *testing.T, base, change map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(files map[string]string) {
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write(base)
	run("init", "-q")
	run("add", "-A")
	run("commit", "-q", "-m", "one")
	write(change)
	run("add", "-A")
	return dir
}

func TestReposTogether(t *testing.T) {
	const same = "cmp api ../app/api"
	for name, c := range map[string]struct {
		web    string // what the change makes of the api of web
		checks []contract.Check
		repo   string // whose check fails
		says   string // in the summary of the last evidence
	}{
		"both fit": {web: "two\n", says: "exit code 0, before the change 1, with all repos",
			checks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"}, {Name: "fits", Command: same + " && grep two api", Repo: "team/web"}}},
		"web does not fit": {web: "three\n", repo: "team/web", says: "exit code 1",
			checks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"}, {Name: "fits", Command: same, Repo: "team/web"}}},
		"a check for every repo": {web: "three\n", repo: "team/web", says: "exit code 1",
			checks: []contract.Check{{Name: "two", Command: "grep two api"}}},
		"a check that cannot fail": {web: "two\n", repo: "team/web", says: "no check of the plan can fail",
			checks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"}, {Name: "nothing", Command: "true", Repo: "team/web"}}},
		"a test that the change bends": {web: "three\n", repo: "team/web", says: `with the original version of "api_test.sh"`,
			checks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"}, {Name: "own test", Command: "sh api_test.sh", Repo: "team/web"}}},
	} {
		t.Run(name, func(t *testing.T) {
			box := &local{}
			plan := contract.Plan{AcceptanceChecks: c.checks}
			var in []ports.CheckIn
			for repo, clone := range map[string]string{
				"team/app": patched(t, map[string]string{"api": "one\n"}, map[string]string{"api": "two\n"}),
				"team/web": patched(t, map[string]string{"api": "old\n", "api_test.sh": same + "\n"}, map[string]string{"api": c.web, "api_test.sh": "true\n"}),
			} {
				own := plan
				own.AcceptanceChecks = plan.ChecksOf(repo)
				in = append(in, ports.CheckIn{Repo: repo, Clone: clone, Plan: own, Image: "i", Sandbox: box})
			}
			slices.SortFunc(in, func(a, b ports.CheckIn) int { return strings.Compare(a.Repo, b.Repo) })
			r := tests{runner: &runner{base: map[string]outcome{}}}

			// The round of each repo leaves these checks out.
			for _, x := range in {
				x.Apart = true
				if ev, _, err := r.Check(t.Context(), x); err != nil || slices.ContainsFunc(ev, func(e contract.Evidence) bool { return e.Result == "failed" }) {
					t.Fatalf("%s alone: %+v %v", x.Repo, ev, err)
				}
			}
			if len(box.seen) != 0 {
				t.Fatalf("a repo alone ran %q", box.seen)
			}

			ev, _, err := r.Together(t.Context(), in)
			if err != nil || len(ev) != 2 || len(ev[0]) != 1 || ev[0][0].Result != "passed" || len(ev[1]) == 0 {
				t.Fatalf("%+v %v", ev, err)
			}
			last := ev[1][len(ev[1])-1]
			if want := map[bool]string{true: "passed", false: "failed"}[c.repo == ""]; last.Result != want || !strings.HasPrefix(last.Name, "plan of team/web: ") || !strings.Contains(last.Summary, c.says) {
				t.Errorf("%+v, wanted %s with %q", last, want, c.says)
			}
		})
	}
}

func TestFoldersOfRepos(t *testing.T) {
	for want, repos := range map[string][]string{
		"app web":       {"a/app", "a/web"},
		"a-app b-app":   {"a/app", "b/app"},
		"":              {"a/b-c", "a-b/c", "x/c"},
		"g-s-app h-App": {"g/s/app", "h/App"},
		"x-.git y-web":  {"x/.git", "y/web"},
	} {
		var in []ports.CheckIn
		for _, r := range repos {
			in = append(in, ports.CheckIn{Repo: r})
		}
		if got, err := folders(in); strings.Join(got, " ") != want || (err != nil) != (want == "") {
			t.Errorf("%v: %v %v, want %q", repos, got, err, want)
		}
	}
}
