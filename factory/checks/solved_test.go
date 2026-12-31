package checks

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestSolvedComparesTheTargetWithTheCommitBefore(t *testing.T) {
	dir := patched(t, map[string]string{"api": "one\n"}, map[string]string{"api": "two\n"})
	run := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	before := run("rev-parse", "HEAD")
	run("commit", "-q", "-m", "two")
	if err := os.WriteFile(filepath.Join(dir, "api"), []byte("three\n"), 0o600); err != nil { // no commit has it
		t.Fatal(err)
	}
	solve := func(commands ...string) []ports.Compared {
		t.Helper()
		var p contract.Plan
		for _, c := range commands {
			p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: c, Command: c})
		}
		out, err := counter().Solved(t.Context(), ports.CheckIn{Clone: dir, Image: "i", Sandbox: host{}, Plan: p}, before)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const now, was, always, killedNow, never = "grep two api", "grep one api", "test -e api", "grep one api || kill -9 $$", "grep three api"
	got := solve(now, always, killedNow, was, never)
	want := []ports.Compared{{Check: now, Before: "failed", Now: "passed"}, {Check: always, Before: "passed", Now: "passed"},
		{Check: killedNow, Before: "passed", Now: "unclear"}, {Check: was, Before: "passed", Now: "failed"}} // the last one is not asked any more
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	if _, err := counter().Solved(t.Context(), ports.CheckIn{Clone: dir, Image: "i", Sandbox: host{}}, "no-such-commit"); err == nil {
		t.Error("a commit that is not there was compared")
	}
}
