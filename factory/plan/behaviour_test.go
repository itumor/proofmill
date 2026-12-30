package plan

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/itumor/proofmill/factory/checks" // registers the tests check
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// shellBox runs the command of a check in its tree, without a container.
type shellBox struct{}

func (shellBox) Ready(context.Context, string) error { return nil }
func (shellBox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	c := exec.CommandContext(ctx, "sh", "-c", r.Command[4]) // sh -c WRAP sh COMMAND ...
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: c.ProcessState.ExitCode(), Log: string(out) + "\n" + r.Command[6] + " 0\n"}, nil // as the wrapper does
}

// refactor is a plan for sum.sh that says that the behaviour is unchanged.
func refactor(checks ...contract.Check) contract.Plan {
	return contract.Plan{Scope: "s", Changes: []contract.Change{{Repo: "a/b", Files: []string{"sum.sh"}}}, RiskClass: "code",
		AcceptanceChecks: checks, ExpectedResult: "green", Behaviour: "unchanged"}
}

func regression(command string) contract.Check {
	return contract.Check{Name: "sum", Command: command, Regression: true}
}

const (
	sumBefore = "echo $(( $1 + $2 ))\n"
	sumAfter  = "a=$1\nb=$2\necho $((a + b))\n"
	sumCheck  = `test "$(sh sum.sh 2 3)" = 5`
)

// judged plans the given plan and then runs the tests check on a change of sum.sh.
func judged(t *testing.T, p contract.Plan, before, after string) []contract.Evidence {
	t.Helper()
	p, _, err := (planner{}).Plan(t.Context(), given(p, ""))
	if err != nil {
		t.Fatal("the plan was refused:", err)
	}
	if err := contract.ValidatePlan(p); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "sum.sh"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		c := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	write(before)
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	write(after)
	git("add", "-A")

	env := ports.Env{Config: &config.Config{Features: map[string]config.Feature{"tests": {On: true}}}}
	check, ok, err := ports.One[ports.Check](env, "tests")
	if err != nil || !ok {
		t.Fatal("no tests check:", err)
	}
	out, _, err := check.Check(t.Context(), ports.CheckIn{Repo: "a/b", Clone: dir, Image: "i", Sandbox: shellBox{}, Plan: p})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("no evidence")
	}
	return out
}

func wantLast(t *testing.T, out []contract.Evidence, result, says string) {
	t.Helper()
	if last := out[len(out)-1]; last.Result != result || !strings.Contains(last.Summary, says) {
		t.Errorf("%+v, want %s with %q", out, result, says)
	}
}

func TestBehaviourNeedsRegressionCheck(t *testing.T) {
	plain := contract.Check{Name: "sum", Command: sumCheck}
	alone := refactor(regression(sumCheck))
	alone.Behaviour = ""
	for name, p := range map[string]contract.Plan{"no regression check": refactor(plain), "no behaviour": alone} {
		_, _, err := (planner{}).Plan(t.Context(), given(p, ""))
		if err == nil || !ports.IsFinal(err) || !strings.HasPrefix(err.Error(), "refused: ") || !strings.Contains(err.Error(), "behaviour") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := (planner{}).Plan(t.Context(), given(refactor(plain, regression(sumCheck)), "")); err != nil {
		t.Error("one regression check is enough:", err)
	}
}

func TestRegressionCheckPassesBeforeAndAfter(t *testing.T) {
	out := judged(t, refactor(regression(sumCheck)), sumBefore, sumAfter)
	if len(out) != 1 || out[0].Name != "plan: sum" {
		t.Errorf("%+v", out)
	}
	wantLast(t, out, "passed", "exit code 0, before the change 0")
}

func TestRegressionCheckFailsOnOneSide(t *testing.T) {
	const wrong = "echo 0\n"
	wantLast(t, judged(t, refactor(regression(sumCheck)), sumBefore, wrong), "failed", "exit code 1, before the change 0")
	wantLast(t, judged(t, refactor(regression(sumCheck)), wrong, sumAfter), "failed", "has to pass before the change too")
}

func TestSkippedRegressionCheckIsRefused(t *testing.T) {
	// It passes with nonsense in every file, and then in an empty folder too.
	wantLast(t, judged(t, refactor(regression("test -f sum.sh")), sumBefore, sumAfter), "failed", "says nothing about the change")
	wantLast(t, judged(t, refactor(regression("test -d .")), sumBefore, sumAfter), "failed", "proves nothing")
}

// A check without the mark is judged as in every other plan.
func TestOtherChecksOfARefactoring(t *testing.T) {
	there := contract.Check{Name: "there", Command: "test -f sum.sh"}
	split := contract.Check{Name: "split", Command: "grep -q '^a=' sum.sh"}
	out := judged(t, refactor(there, split, regression(sumCheck)), sumBefore, sumAfter)
	if len(out) != 3 || out[0].Result != "skipped" || out[1].Result != "passed" || out[2].Result != "passed" {
		t.Errorf("%+v", out)
	}
	wantLast(t, judged(t, refactor(regression(sumCheck), split), sumBefore, sumBefore+"\n"), "failed", "exit code 1")
}
