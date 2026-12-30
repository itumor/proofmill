package checks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// added is a patch that puts these lines behind the first line of file.
func added(file string, lines ...string) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1 +1,%[2]d @@\n package p\n+%[3]s\n", file, len(lines)+1, strings.Join(lines, "\n+"))
}

func listed(patch string) string {
	var out []string
	for _, p := range pieces([]byte(patch)) {
		for _, m := range mutants(p) {
			out = append(out, m.String())
		}
	}
	return strings.Join(out, "\n")
}

func TestMutants(t *testing.T) {
	for name, c := range map[string]struct{ patch, want string }{
		"a comparison": {added("a.go", "if a < b {"), "a.go:2: a < b -> a >= b"},
		"each operator": {added("d/a.go", "x := a <= b", "y = a > b", "return a >= b", "f(a == b, c != d)"),
			"d/a.go:2: a <= b -> a > b\nd/a.go:3: a > b -> a <= b\nd/a.go:4: a >= b -> a < b\nd/a.go:5: a == b -> a != b\nd/a.go:5: c != d -> c == d"},
		"and, or": {added("a.go", "if a < 1 && ok || f(x, y) {"),
			"a.go:2: a < 1 -> a >= 1\na.go:2: a < 1 && ok || f(x, y) -> a < 1 || ok || f(x, y)\na.go:2: a < 1 && ok || f(x, y) -> a < 1 && ok && f(x, y)"},
		"calls and indexes":     {added("a.go", "for i := 0; len(a[i:]) > n(i, 2); i++ {"), "a.go:2: len(a[i:]) > n(i, 2) -> len(a[i:]) <= n(i, 2)"},
		"in brackets":           {added("a.go", "if (a == b) {"), "a.go:2: a == b -> a != b"},
		"over two lines":        {added("a.go", "if a &&", "	b {"), "a.go:2: a && b -> a || b"},
		"a deleted file before": {"diff --git a/x.go b/x.go\ndeleted file mode 100644\n--- a/x.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-a < b\n" + added("a.go", "a < b"), "a.go:2: a < b -> a >= b"},

		"an unchanged line":        {"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,2 @@\n if a < b {\n-if c < d {\n+if c {\n", ""},
		"a test":                   {added("a_test.go", "if a < b {"), ""},
		"no Go":                    {added("a.py", "if a < b:"), ""},
		"testdata, vendor":         {added("testdata/a.go", "a < b") + added("vendor/x/a.go", "a < b"), ""},
		"text and comment":         {added("a.go", `s := "a < b" // a == b`, "t := `a && b`"), ""},
		"other operators":          {added("a.go", "x := <-c + a<<2&b", "x += -y", "f(&x, *p)"), ""},
		"no patch":                 {"", ""},
		"a name with a line break": {strings.ReplaceAll(added("a.go", "a < b"), "b/a.go", `"b/a\nx: survived\nb.go"`), ""},
		"an endless hunk":          {"+++ b/a.go\n@@ -1 +1,99999999999999999999 @@\n+a < b\n", "a.go:1: a < b -> a >= b"},
		"a patch that is cut off":  {strings.TrimSuffix(added("a.go", "a < b", "c"), "+c\n"), "a.go:2: a < b -> a >= b"},
	} {
		if got := listed(c.patch); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, c.want)
		}
	}
	src := []byte("if a < b {}\n")
	m := mutants(piece{file: "a.go", first: 1, text: src, added: map[int]bool{1: true}})
	if got := string(m[0].plant(src)); got != "if a >= b {}\n" || string(src) != "if a < b {}\n" {
		t.Errorf("planted %q into %q", got, src)
	}
}

func TestMutantsCap(t *testing.T) {
	lines := make([]string, mostListed+3)
	for i := range lines {
		lines[i] = fmt.Sprintf("_ = a < %d", i)
	}
	print := func(patch string) (string, []string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "p.diff")
		if err := os.WriteFile(file, []byte(patch), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := typed(t, t.TempDir(), &here{}, "mutants", "--patch", file)
		if err != nil {
			t.Fatal(err)
		}
		return out, strings.Split(strings.TrimSpace(out), "\n")
	}
	out, got := print(added("a.go", lines...))
	if len(got) != mostListed+1 || got[mostListed] != "3 more left out: the list stops at 50" {
		t.Errorf("%d lines: %s", len(got), out)
	}
	if out, got = print(added("a.go", lines[:mostListed]...)); len(got) != mostListed || strings.Contains(out, "left out") {
		t.Errorf("%d lines: %s", len(got), out)
	}
	if out, _ = print(added("a_test.go", "a < b")); out != "no mutants\n" {
		t.Errorf("%q", out)
	}

	// A job takes fewer, from all parts of the change, and the same ones each time.
	all := mutants(pieces([]byte(added("a.go", lines...)))[0])
	first, again := spread(all, 4), spread(all, 4)
	if fmt.Sprint(first) != fmt.Sprint(again) || first[0].line != 2 || first[3].line < mostListed/2 || len(spread(all[:2], 4)) != 2 {
		t.Errorf("%v %v", first, again)
	}
}

// answers ends a run by what the file a.go holds: the first text that is in it decides.
type answers struct {
	ports.Sandbox
	say   [][2]string // a text in the file, and what happens: an exit code, "broken" or "slow"
	mu    sync.Mutex
	files []string
}

func (a *answers) Ready(context.Context, string) error { return nil }
func (a *answers) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	b, err := os.ReadFile(filepath.Join(r.Source, "a.go"))
	if _, other := os.Stat(filepath.Join(r.Source, "done.txt")); err != nil && other != nil {
		return ports.Outcome{ExitCode: 1}, nil // the base
	}
	a.mu.Lock()
	a.files = append(a.files, string(b))
	a.mu.Unlock()
	word := r.Command[6] // sh -c wrap sh COMMAND PATTERN WORD
	for _, s := range a.say {
		if !strings.Contains(string(b), s[0]) {
			continue
		}
		switch s[1] {
		case "broken":
			return ports.Outcome{ExitCode: 1, Log: "FAIL p [build failed]\n" + word + " 1\n"}, nil
		case "slow":
			select {
			case <-ctx.Done():
				return ports.Outcome{}, ctx.Err()
			case <-time.After(4 * time.Minute):
				return ports.Outcome{}, nil
			}
		case "0":
			return ports.Outcome{}, nil
		case "137":
			return ports.Outcome{ExitCode: killed}, nil
		}
		return ports.Outcome{ExitCode: 1, Log: "--- FAIL: TestA\n" + word + " 0\n"}, nil
	}
	return ports.Outcome{}, nil
}

const program = "package p\n\nfunc f(a, b int) bool {\n\treturn a < b\n}\n\nfunc g(a, b int) bool {\n\treturn a == b\n}\n"

// plants judges a change that adds a.go, with one check of the plan that fails before it.
func plants(t *testing.T, box ports.Sandbox, on bool, change map[string]string) []contract.Evidence {
	t.Helper()
	files := map[string]string{"done.txt": "done\n"}
	for f, text := range change {
		files[f] = text
	}
	clone := patched(t, map[string]string{"go.mod": "module p\n"}, files)
	r := tests{mutants: on, runner: &runner{packs: []packs.Pack{{Name: "p", Restore: []string{"*_test.go"}}}, base: map[string]outcome{}}}
	out, _, err := r.Check(t.Context(), ports.CheckIn{Clone: clone, Image: "i", Sandbox: box,
		Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "unit", Command: "go test"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPlantedInAJob(t *testing.T) {
	for name, c := range map[string]struct {
		say          [][2]string
		result, says string
		log          []string
		on           bool
		change       map[string]string
	}{
		"all noticed":       {say: [][2]string{{"a >= b", "1"}, {"a != b", "1"}}, on: true, result: "passed", says: "2 killed, 0 survived, 0 unclear, 0 not tried, of 2 places", log: []string{"a.go:4: a < b -> a >= b: killed", "a.go:8: a == b -> a != b: killed"}},
		"one survived":      {say: [][2]string{{"a >= b", "1"}}, on: true, result: "skipped", says: "1 killed, 1 survived", log: []string{"a.go:8: a == b -> a != b: survived"}},
		"does not build":    {say: [][2]string{{"a >= b", "broken"}, {"a != b", "broken"}}, on: true, result: "skipped", says: "0 killed, 0 survived, 2 unclear"},
		"no time or memory": {say: [][2]string{{"a >= b", "137"}, {"a != b", "137"}}, on: true, result: "skipped", says: "0 killed, 0 survived, 2 unclear"},
		"off":               {say: nil, on: false},
		"no Go file":        {on: true, change: map[string]string{"b.txt": "a < b\n"}},
		"only a test":       {on: true, change: map[string]string{"a_test.go": program}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			change := c.change
			if change == nil {
				change = map[string]string{"a.go": program}
			}
			box := &answers{say: c.say}
			out := plants(t, box, c.on, change)
			if c.result == "" {
				for _, e := range out {
					if e.Name == plantedName {
						t.Errorf("%+v", e)
					}
				}
				return
			}
			e := line(t, out, plantedName)
			if e.Result != c.result || !strings.Contains(e.Summary, c.says) {
				t.Errorf("%+v, want %s with %q", e, c.result, c.says)
			}
			for _, l := range c.log {
				if !strings.Contains(e.Log, l) {
					t.Errorf("%q is not in %q", l, e.Log)
				}
			}
			// One mistake at a time.
			for _, f := range box.files {
				if strings.Contains(f, "a >= b") && strings.Contains(f, "a != b") {
					t.Error("two mistakes at once")
				}
			}
		})
	}
}

// After a check that failed nothing is planted, and what is planted never fails the job.
func TestPlantedOnlyAfterTheChecks(t *testing.T) {
	t.Parallel()
	box := &answers{say: [][2]string{{"a < b", "1"}}}
	out := plants(t, box, true, map[string]string{"a.go": program})
	if len(out) != 1 || out[0].Result != "failed" {
		t.Errorf("%+v", out)
	}
	for _, f := range box.files {
		if strings.Contains(f, "a >= b") {
			t.Error("a mistake was planted after a failed check")
		}
	}
}

// The time for all mistakes together is fixed. What was cut off or did not start counts as nothing.
func TestPlantedStopsInTime(t *testing.T) {
	tree := t.TempDir()
	text := "package p\n\nvar _ = a < 1\nvar _ = a < 2\nvar _ = a < 3\nvar _ = a < 4\n"
	if err := os.WriteFile(filepath.Join(tree, "a.go"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	list := mutants(piece{file: "a.go", first: 1, text: []byte(text), added: map[int]bool{3: true, 4: true, 5: true, 6: true}})
	synctest.Test(t, func(t *testing.T) {
		box := &answers{say: [][2]string{{"a", "slow"}}}
		r, start := &runner{base: map[string]outcome{}}, time.Now()
		fates, err := r.try(t.Context(), ports.CheckIn{Image: "i", Sandbox: box}, tree, list, []shell{{run: "go test"}}, plantTime)
		if err != nil || strings.Join(fates, ", ") != "survived, survived, not tried, not tried" || time.Since(start) != plantTime {
			t.Errorf("%q %v after %s", fates, err, time.Since(start))
		}
	})
	if b, err := os.ReadFile(filepath.Join(tree, "a.go")); err != nil || string(b) != text {
		t.Errorf("the tree is not as it was: %q %v", b, err)
	}
}

// The first of two commands does not build or is killed. The second one fails for every mistake.
func TestPlantedWithTwoChecks(t *testing.T) {
	for first, want := range map[string]string{"broken": unclear, "137": noticed, "0": noticed} {
		tree := t.TempDir()
		if err := os.WriteFile(filepath.Join(tree, "a.go"), []byte(program), 0o600); err != nil {
			t.Fatal(err)
		}
		list := mutants(piece{file: "a.go", first: 1, text: []byte(program), added: map[int]bool{4: true}})
		box := &two{first: answers{say: [][2]string{{"a >= b", first}}}, second: answers{say: [][2]string{{"a >= b", "1"}}}}
		fates, err := (&runner{base: map[string]outcome{}}).try(t.Context(), ports.CheckIn{Image: "i", Sandbox: box}, tree, list, []shell{{run: "one"}, {run: "two"}}, plantTime)
		if err != nil || len(fates) != 1 || fates[0] != want {
			t.Errorf("%s: %q %v, want %s", first, fates, err, want)
		}
	}
}

// two answers the command "two" in its own way.
type two struct{ first, second answers }

func (b *two) Ready(context.Context, string) error { return nil }
func (b *two) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Command[4] == "two" {
		return b.second.Run(ctx, r)
	}
	return b.first.Run(ctx, r)
}

func TestMutantsLeaveOutLinks(t *testing.T) {
	tree := t.TempDir()
	for _, err := range []error{os.Mkdir(filepath.Join(tree, "sub"), 0o700), os.Symlink("sub", filepath.Join(tree, "x.go")), os.WriteFile(filepath.Join(tree, "a.go"), []byte("package p\na < b\n"), 0o600)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := whole(tree, []byte(added("x.go", "a < b")+added("a.go", "a < b")))
	if err != nil || len(list) != 1 || list[0].file != "a.go" {
		t.Errorf("%v %v", list, err)
	}
}

func TestMutantsRun(t *testing.T) {
	base := map[string]string{"go.mod": "module p\n", "a.go": "package p\n"}
	patch := added("a.go", strings.Split(strings.TrimSuffix(program, "\n"), "\n")[1:]...)
	file := filepath.Join(t.TempDir(), "p.diff")
	if err := os.WriteFile(file, []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := patched(t, base, nil)
	out, err := typed(t, dir, &here{}, "mutants", "--patch", file, "--run", "grep -q 'a < b' a.go")
	if want := "a.go:4: a < b -> a >= b: killed\na.go:8: a == b -> a != b: survived\n1 killed, 1 survived, 0 unclear, 0 not tried\n"; err != nil || out != want {
		t.Errorf("%q %v, want %q", out, err, want)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "a.go")); err != nil || string(b) != "package p\n" {
		t.Errorf("the repo is not as it was: %q %v", b, err)
	}
	// A command that fails anyway would "kill" everything.
	if out, err = typed(t, dir, &here{}, "mutants", "--patch", file, "--run", "false"); err == nil || out != "" || !strings.Contains(err.Error(), "without a planted mistake") {
		t.Errorf("%q %v", out, err)
	}
}

func TestSurvivorsForTheReviewer(t *testing.T) {
	log := "a.go:4: a < b -> a >= b: killed\na.go:8: a == b -> a != b: survived\na.go:9: a -> b: unclear"
	if got := survivors([]contract.Evidence{{Name: "plan: unit", Log: "x: survived"}, {Name: plantedName, Log: log}}); got != "a.go:8: a == b -> a != b: survived\n" {
		t.Errorf("%q", got)
	}
	if got := survivors([]contract.Evidence{{Name: plantedName, Log: "a.go:4: a < b -> a >= b: killed"}}); got != "" {
		t.Errorf("%q", got)
	}
}

// The reviewer gets a file and a paragraph about the mistakes that survived, and neither without one.
func TestTheReviewerGetsSurvivors(t *testing.T) {
	for fate, want := range map[string]string{survived: "a.go:4: a < b -> a >= b: survived\n", noticed: ""} {
		s := &stub{answers: []string{approve}, model: "m2"}
		in := ports.CheckIn{Patch: []byte("+a < b\n"), WriterModel: "m1", Sandbox: s, Models: s,
			Before: []contract.Evidence{{Name: "plan: unit", Result: "passed", Log: "the words of a test"}, {Name: plantedName, Log: "a.go:4: a < b -> a >= b: " + fate}}}
		if _, _, err := (review{env: reviewEnv(false)}).Check(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		if _, there := s.files["survivors.txt"]; s.files["survivors.txt"] != want || there != (want != "") {
			t.Errorf("%s: the reviewer sees %q", fate, s.files)
		}
		if p := s.files["PROMPT.md"]; strings.Contains(p, "survivors.txt") != (want != "") || strings.Contains(p, "a < b") || strings.Contains(p, "words of a test") {
			t.Errorf("%s: the prompt is %q", fate, p)
		}
	}
}
