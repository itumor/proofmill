package checks

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// wrapped runs the wrapper itself in the tree, each time with files of its own.
type wrapped struct {
	ports.Sandbox
	t *testing.T
}

func (w wrapped) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	args := slices.Clone(r.Command)
	args[2] = strings.ReplaceAll(args[2], "/tmp/proofmill.", filepath.Join(w.t.TempDir(), "proofmill."))
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = r.Source
	out, err := cmd.CombinedOutput()
	if err != nil && !errors.As(err, new(*exec.ExitError)) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: cmd.ProcessState.ExitCode(), Log: string(out)}, nil
}

// goTest is the evidence of a pack whose test command is the file test.sh of the base.
func goTest(t *testing.T, script string) contract.Evidence {
	t.Helper()
	clone := patched(t, map[string]string{"test.sh": script}, map[string]string{"done.txt": "done\n"})
	r := tests{runner: &runner{packs: []packs.Pack{{Name: "go", Tests: []packs.Test{{Name: "go test", Run: "sh test.sh", Passed: "--- PASS: "}}}},
		limits: contract.Limits{TimeoutS: 60 + grace}, base: map[string]outcome{}}}
	out, _, err := r.Check(t.Context(), ports.CheckIn{Clone: clone, Image: "i", Sandbox: wrapped{t: t}, Apart: true})
	if err != nil {
		t.Fatal(err)
	}
	return line(t, out, "go: go test")
}

const manyPass = "i=0; while [ $i -lt 2000 ]; do echo \"--- PASS: TestFine$i (0.00s)\"; i=$((i+1)); done\n"

func TestFailedNamesSurviveTheCut(t *testing.T) {
	e := goTest(t, "echo '--- FAIL: TestEarly (0.01s)'\necho '    --- FAIL: TestEarly/in_a_part (0.01s)'\n"+manyPass+"echo the end\nexit 1\n")
	if e.Result != "skipped" || e.FailedTests != "TestEarly\nTestEarly/in_a_part" {
		t.Errorf("%s, %q", e.Result, e.FailedTests)
	}
	if !strings.Contains(e.Log, "--- FAIL: TestEarly (0.01s)") || !strings.HasSuffix(e.Log, "the end") || len(e.Log) > maxLog {
		t.Errorf("%d bytes: %s", len(e.Log), e.Log)
	}
	if !strings.Contains(e.Summary, "2000 tests passed, before the change 2000") {
		t.Error("the count:", e.Summary)
	}

	// Many failures take only a part of the log, and no name is cut in two.
	e = goTest(t, "i=0; while [ $i -lt 2000 ]; do echo \"--- FAIL: TestBad$i (0.00s)\"; i=$((i+1)); done\n"+manyPass+"echo the end\nexit 1\n")
	names := strings.Split(e.FailedTests, "\n")
	if len(names) < 20 || len(names) > 100 || len(e.Log) > maxLog || !strings.HasSuffix(e.Log, "the end") {
		t.Errorf("%d names, %d bytes", len(names), len(e.Log))
	}
	for i, n := range names {
		if n != fmt.Sprintf("TestBad%d", i) {
			t.Errorf("name %d is %q", i, n)
		}
	}

	// A short output stays as it is.
	if e = goTest(t, "echo '--- FAIL: TestA (0.01s)'\nexit 1\n"); e.Log != "--- FAIL: TestA (0.01s)" || e.FailedTests != "TestA" {
		t.Errorf("%+v", e)
	}

	// What other runners print, with a terminal code in it and a test that TAP does not count.
	e = goTest(t, `cat <<'E'
FAIL	a/b [build failed]
FAIL	a/c	0.1s
FAIL: test_x (m.T.test_x)
ERROR: something else
FAILED tests/a.py::test_y - assert 1
tests/a.py::test_z FAILED [ 10%]
  not ok 3 - adds two numbers
not ok 4 - later # TODO
E
printf '\033[31m--- FAIL: TestRed\033[0m (0s)\n'
exit 1
`)
	if want := "a/b\ntest_x\ntests/a.py::test_y\ntests/a.py::test_z\nadds two numbers\nTestRed"; e.FailedTests != want {
		t.Errorf("%q", e.FailedTests)
	}
}

func TestSkippedBecauseBrokenBefore(t *testing.T) {
	const bad = "echo '--- FAIL: TestA (0s)'; echo '--- PASS: TestB (0s)'\n"
	for name, c := range map[string]struct {
		script, result string
		broken         bool
	}{
		"fails before and after":   {bad + "exit 1\n", "skipped", true},
		"passes before and after":  {"echo '--- PASS: TestB (0s)'\n", "passed", false},
		"no test found":            {"true\n", "skipped", false},
		"only the change fails":    {bad + "[ ! -e done.txt ]\n", "failed", false},
		"the change repairs it":    {bad + "[ -e done.txt ]\n", "passed", false},
		"the change loses a test":  {"echo '--- FAIL: TestA (0s)'\n[ -e done.txt ] || echo '--- PASS: TestB (0s)'\nexit 1\n", "failed", false},
		"the change swaps a test":  {"echo '--- FAIL: TestA (0s)'\nif [ -e done.txt ]; then echo '--- PASS: TestC (0s)'; else echo '--- PASS: TestB (0s)'; fi\nexit 1\n", "failed", false},
		"another test fails later": {"if [ -e done.txt ]; then echo '--- FAIL: TestNew (0s)'; else echo '--- FAIL: TestA (0s)'; fi\nexit 1\n", "skipped", true},
	} {
		e := goTest(t, c.script)
		want := ""
		if c.broken {
			want = "TestA" // what fails without the change
		}
		if e.Result != c.result || e.BrokenBefore != c.broken || e.FailedTests != want {
			t.Errorf("%s: %+v", name, e)
		}
	}
	// A check that is flaky is skipped for another reason.
	b := &busy{exits: map[string][]int{"base": {0}, "original": {1, 0}, "new": {0}}}
	list := []packs.Pack{{Name: "p", Tests: []packs.Test{{Name: "one", Run: "one"}}}}
	if e := line(t, judged(t, b, tests{flaky: true}, list, contract.Plan{}), "p: one"); e.Result != "skipped" || e.BrokenBefore {
		t.Errorf("flaky: %+v", e)
	}
}

// The tests of this repo run wrap too, and a job on this repo runs them inside of wrap.
func TestWrapInsideOfWrap(t *testing.T) {
	cmd := exec.Command("sh", "-c", wrap, "sh", `echo '--- PASS: TestEarly (0s)'; sh -c "$INNER" sh true "" INNER 60 40960; echo '--- PASS: TestLate (0s)'`, "--- PASS: ", "OUTER", "60", "40960")
	cmd.Env = append(cmd.Environ(), "INNER="+wrap)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "\nOUTER 2\n") {
		t.Errorf("%v: %s", err, out)
	}
}
