package plan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A job that is done again is planned on its own commit. The planner must not find what came later, also not
// in the history.
func TestPlanOnAnOldCommit(t *testing.T) {
	seen := false
	f := &fake{answers: []string{graphAnswer()}}
	f.check = func(src string) {
		seen = true
		dir := filepath.Join(src, "repos", "a/app")
		if _, err := os.Stat(filepath.Join(dir, "solution.go")); !os.IsNotExist(err) {
			t.Errorf("the planner sees the solution: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
			t.Error(err)
		}
		if log := gitIn(t, dir, "log", "--all", "--format=%s"); log != "x\n" {
			t.Errorf("the planner sees the commits %q", log)
		}
	}
	p, in := twoRepos(t, f, false)
	remote := filepath.Join(graphRemotes, "a/app")
	old := strings.TrimSpace(gitIn(t, remote, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(remote, "solution.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, remote, "add", ".")
	gitIn(t, remote, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qm", "the solution")

	in.Base = old
	if _, _, err := p.Plan(t.Context(), in); err == nil || !strings.Contains(err.Error(), "exactly one repo") {
		t.Errorf("one commit for two repos: %v", err)
	}
	in.Repos = in.Repos[:1]
	if _, _, err := p.Plan(t.Context(), in); err != nil || !seen {
		t.Fatal(seen, err)
	}
}
