package checks

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

func TestFlakyVerdict(t *testing.T) {
	runs := func(exits ...int) (out []outcome) {
		for _, x := range exits {
			out = append(out, outcome{exit: x})
		}
		return
	}
	for name, c := range map[string]struct {
		runs []outcome
		want string
	}{
		"pass and fail in turn":         {runs(0, 1, 0), "flaky"},
		"only the last one differs":     {runs(0, 0, 1), "flaky"},
		"another failure":               {runs(1, 2, 1), "flaky"},
		"another count":                 {[]outcome{{passed: 3}, {passed: 3}, {passed: 2}}, "flaky"},
		"always passes":                 {runs(0, 0, 0), "stable"},
		"always fails":                  {runs(1, 1, 1), "stable"},
		"other text, time and names":    {[]outcome{{log: "a", names: "x"}, {log: "b", names: "y"}}, "stable"},
		"one was killed":                {runs(0, killed, 0), "stable"},
		"one was killed, others differ": {runs(0, killed, 1), "flaky"},
		"all but one were killed":       {runs(0, killed, killed), ""},
		"one run":                       {runs(1), ""},
	} {
		if got := steady(c.runs); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// flakily judges a change with one test of a pack, with the setting on.
func flakily(t *testing.T, b *busy) []contract.Evidence {
	t.Helper()
	return judged(t, b, tests{flaky: true}, []packs.Pack{{Name: "p", Tests: []packs.Test{{Name: "one", Run: "one"}}}}, contract.Plan{})
}

func TestFlakyInAJob(t *testing.T) {
	t.Run("the change passes and fails", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {1, 1, 0, 1}, "new": {0}}}
		out := flakily(t, b)
		e := line(t, out, "p: one")
		wants(t, e, "skipped", "flaky, and it was not before the change, so the change may be the reason: exit codes with the change 1, 1, 0, 1, before the change 0, 0, 0, 0", b, "original", 1+repeats)
		wants(t, e, "skipped", "", b, "base", 1+repeats)
		if e.Log != "run 1 in original" {
			t.Errorf("the log is not that of the failure: %q", e.Log)
		}
		if e := line(t, out, "p: one with the new tests"); e.Result != "passed" {
			t.Errorf("the job did not go on: %+v", e)
		}
	})
	t.Run("the base too", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0, 1, 0}, "original": {1, 0}, "new": {0}}}
		wants(t, line(t, flakily(t, b), "p: one"), "skipped", "flaky, also before the change", b, "original", 1+repeats)
	})
	// The first run passed 3 tests, a lucky one 5 and the others 4. With the new tests 4 pass, as before the change.
	t.Run("a lucky run sets no mark", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {1, 0, 0, 0}, "new": {0}}, passed: map[string][]int{"base": {4}, "original": {3, 5, 4, 4}, "new": {4}}}
		out := judged(t, b, tests{flaky: true}, []packs.Pack{{Name: "p", Tests: []packs.Test{{Name: "one", Run: "one", Passed: "ok"}}}}, contract.Plan{})
		wants(t, line(t, out, "p: one"), "skipped", "exit code 1; flaky, and it was not before the change", b, "original", 1+repeats)
		wants(t, line(t, out, "p: one with the new tests"), "passed", "4 tests passed", b, "new", 1)
	})
	t.Run("only with the new tests", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {0}, "new": {1, 0}}}
		out := flakily(t, b)
		wants(t, line(t, out, "p: one"), "passed", "exit code 0", b, "original", 1)
		wants(t, line(t, out, "p: one with the new tests"), "skipped", "flaky", b, "new", 1+repeats)
	})
}

// What must not count as flaky: the writer has to repair it, as without the setting.
func TestNotFlaky(t *testing.T) {
	t.Run("fails every time", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {1}, "new": {0}}}
		out := flakily(t, b)
		wants(t, line(t, out, "p: one"), "failed", "exit code 1; no run was good", b, "original", 1+repeats)
		if len(out) != 1 {
			t.Errorf("the job went on: %+v", out)
		}
	})
	t.Run("fails in more than one way", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {1, 2, 1, 2}, "new": {0}}}
		wants(t, line(t, flakily(t, b), "p: one"), "failed", "no run was good", b, "original", 1+repeats)
	})
	t.Run("fails every time, and the base is flaky", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0, 1, 0}, "original": {1}, "new": {0}}}
		wants(t, line(t, flakily(t, b), "p: one"), "failed", "although it is flaky before the change", b, "original", 1+repeats)
	})
	t.Run("out of time or memory", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {killed, killed, 0}, "new": {0}}}
		wants(t, line(t, flakily(t, b), "p: one"), "failed", twice, b, "original", 2)
	})
	t.Run("passes at once", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {0}, "original": {0, 1}, "new": {0, 1}}}
		wants(t, line(t, flakily(t, b), "p: one"), "passed", "exit code 0", b, "original", 1)
	})
	t.Run("a check of the plan", func(t *testing.T) {
		t.Parallel()
		b := &busy{exits: map[string][]int{"base": {1}, "new": {1, 0}}}
		out := judged(t, b, tests{flaky: true}, nil, contract.Plan{AcceptanceChecks: []contract.Check{{Name: "one", Command: "one"}}})
		e := line(t, out, "plan: one")
		wants(t, e, "failed", "exit code 1, before the change 1", b, "new", 1)
		if strings.Contains(e.Summary, "flaky") {
			t.Errorf("%+v", e)
		}
	})
}

// The setting reaches the check, and without it a command that failed is not tried again.
func TestFlakySetting(t *testing.T) {
	for name, settings := range map[string]map[string]any{"on": {"flaky": true}, "off": {"flaky": false}, "not set": nil} {
		// It fails in the first run with the change and passes in every later one.
		command := "test ! -f done.txt || ! mkdir " + filepath.Join(t.TempDir(), "ran")
		base := map[string]string{".proofmill/checks.yaml": "tests:\n  - { name: unit, run: '" + command + "' }\n"}
		out, runs := judge(t, settings, base, nil)
		n := 0
		for _, r := range runs {
			if r == command {
				n++
			}
		}
		want, often := "failed", 2
		if name == "on" {
			want, often = "skipped", 2+2*repeats
		}
		if e := line(t, out, "repo: unit"); e.Result != want || n != often {
			t.Errorf("%s: %+v after %d runs, want %s after %d", name, e, n, want, often)
		}
	}
}

// typed runs a command as a person does, in the repo dir and with the sandbox box, and gives what it prints.
func typed(t *testing.T, dir string, box ports.Sandbox, name string, args ...string) (string, error) {
	t.Helper()
	ports.Register("sandbox", "typed", func(ports.Env) (ports.Sandbox, error) { return box, nil })
	t.Chdir(dir)
	c := &config.Config{Routes: []config.Route{{}}, Features: map[string]config.Feature{"sandbox": {On: true, Settings: map[string]any{"provider": "typed"}}}}
	return printed(t, func() error {
		return command.All[name].Run(t.Context(), command.Env{Config: c}, append([]string{"--image", "i"}, args...))
	})
}

// printed gives what a command prints, and its error.
func printed(t *testing.T, run func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	text := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		text <- string(b)
	}()
	old := os.Stdout
	os.Stdout = w
	err = run()
	os.Stdout = old
	w.Close()
	return <-text, err
}

// inTurn ends each run with the next exit code.
type inTurn struct {
	here
	exits []int
	n     int
}

func (c *inTurn) Run(context.Context, ports.Run) (ports.Outcome, error) {
	c.n++
	return ports.Outcome{ExitCode: c.exits[(c.n-1)%len(c.exits)]}, nil
}

func TestFlakyCommand(t *testing.T) {
	files := map[string]string{"a.txt": "a\n", "b c.txt": "b\n"}
	for name, c := range map[string]struct {
		exits []int
		want  string
		fails bool
	}{
		"in turn":     {[]int{0, 1, 0}, "run 1: exit code 0, 0 tests passed\nrun 2: exit code 1, 0 tests passed\nrun 3: exit code 0, 0 tests passed\nflaky\n", true},
		"always good": {[]int{0}, "run 1: exit code 0, 0 tests passed\nrun 2: exit code 0, 0 tests passed\nrun 3: exit code 0, 0 tests passed\nstable\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := typed(t, patched(t, files, nil), &inTurn{exits: c.exits}, "flaky", "--runs", "3", "--", "sh", "test.sh")
			if out != c.want || (err != nil) != c.fails {
				t.Errorf("%q %v", out, err)
			}
		})
	}
	t.Run("in a copy", func(t *testing.T) {
		dir, box := patched(t, files, nil), &here{}
		// What a run leaves behind is not in the repo, and words with a space stay one word.
		out, err := typed(t, dir, box, "flaky", "--runs", "2", "--", "sh", "-c", "test -f 'b c.txt' && touch left")
		if err != nil || !strings.HasSuffix(out, "\nstable\n") || len(box.runs) != 2 {
			t.Errorf("%q %v after %q", out, err, box.runs)
		}
		if _, err := os.Stat(filepath.Join(dir, "left")); err == nil {
			t.Error("the command ran in the repo itself")
		}
	})
	for _, n := range []string{"99", "21", "1", "0", "-1"} {
		box := &here{}
		out, err := typed(t, t.TempDir(), box, "flaky", "--runs", n, "--", "true")
		if err == nil || !strings.Contains(err.Error(), "from 2 to 20") || out != "" || len(box.runs) != 0 {
			t.Errorf("--runs %s: %q %v", n, out, err)
		}
	}
}
