package checks

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

const program = "package p\n\nfunc f(a, b int) bool {\n\treturn a < b\n}\n\nfunc g(a, b int) bool {\n\treturn a == b\n}\n"

// plants judges a change with one check of the plan, which really runs, without a container.
func plants(t *testing.T, on bool, check string, change map[string]string) []contract.Evidence {
	t.Helper()
	files := map[string]string{"done.txt": "done\n"}
	for f, text := range change {
		files[f] = text
	}
	clone := patched(t, map[string]string{"go.mod": "module p\n"}, files)
	r := tests{mutants: on, runner: &runner{packs: []packs.Pack{{Name: "p", Restore: []string{"*_test.go"}}}, base: map[string]outcome{}}}
	out, _, err := r.Check(t.Context(), ports.CheckIn{Clone: clone, Image: "i", Sandbox: &here{},
		Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "unit", Command: "test -f done.txt || exit 1; " + check}}}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPlantedInAJob(t *testing.T) {
	t.Parallel()
	const first, second = "a.go:4: a < b -> a >= b: ", "a.go:8: a == b -> a != b: "
	code := map[string]string{"a.go": program}
	for name, c := range map[string]struct {
		off    bool
		check  string
		change map[string]string
		result string // empty: no such evidence
		says   string
		log    string
	}{
		"all noticed":         {check: "grep -q 'a < b' a.go && grep -q 'a == b' a.go", change: code, result: "passed", says: "2 killed, 0 survived, 0 unclear, 0 not tried, of 2 places", log: first + "killed\n" + second + "killed"},
		"one survived":        {check: "grep -q 'a < b' a.go", change: code, result: "skipped", says: "1 killed, 1 survived", log: first + "killed\n" + second + "survived"},
		"none noticed":        {check: "true", change: code, result: "skipped", says: "0 killed, 2 survived", log: first + "survived\n" + second + "survived"},
		"does not build":      {check: "grep -q 'a < b' a.go || { echo './a.go:4:9: invalid operation'; exit 1; }; grep -q 'a == b' a.go || { echo 'FAIL p [build failed]'; exit 1; }", change: code, result: "skipped", says: "0 killed, 0 survived, 2 unclear"},
		"no time or memory":   {check: "grep -q 'a < b' a.go || exit 137; grep -q 'a == b' a.go || { echo 'signal: killed'; exit 1; }", change: code, result: "skipped", says: "0 killed, 0 survived, 2 unclear"},
		"fails again anyway":  {check: "test ! -f left && { grep -q 'a < b' a.go || { touch left; exit 1; }; }", change: code, result: "skipped", says: "0 killed, 0 survived, 2 unclear"},
		"passes only once":    {check: "test ! -d $HERE/ran || exit 1; test ! -f a.go || mkdir $HERE/ran", change: code, result: "skipped", says: "fail in another run without a mistake"},
		"a check that failed": {check: "false", change: code},
		"off":                 {off: true, check: "true", change: code},
		"no Go file":          {check: "true", change: map[string]string{"b.txt": "a < b\n"}},
		"only a test":         {check: "true", change: map[string]string{"a_test.go": program}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := plants(t, !c.off, strings.ReplaceAll(c.check, "$HERE", t.TempDir()), c.change)
			if c.result == "" {
				if slices.ContainsFunc(out, func(e contract.Evidence) bool { return e.Name == plantedName }) {
					t.Errorf("%+v", out)
				}
				return
			}
			if e := line(t, out, plantedName); e.Result != c.result || !strings.Contains(e.Summary, c.says) || !strings.Contains(e.Log, c.log) {
				t.Errorf("%+v, want %s with %q and %q", e, c.result, c.says, c.log)
			}
		})
	}
}

// slow is a sandbox whose time ends after some of the mistakes.
type slow struct {
	here
	log string
}

func (s *slow) Run(context.Context, ports.Run) (ports.Outcome, error) {
	return ports.Outcome{ExitCode: killed, Log: s.log}, nil
}

// What the time did not reach counts as nothing, and a line that is no fate neither.
func TestPlantedStopsInTime(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "a.go"), []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	list := mutants(piece{file: "a.go", first: 1, text: []byte(program), added: map[int]bool{4: true, 8: true}})
	for log, want := range map[string]string{"": "not tried, not tried", "000 killed\n": "killed, not tried", "000 survived\n001 kil": "survived, not tried", "000 passed\n7 killed\n-1 killed\n": "not tried, not tried"} {
		fates, alone, err := (&runner{}).try(t.Context(), ports.CheckIn{Image: "i", Sandbox: &slow{log: log}}, tree, list, []string{"go test"})
		if err != nil || alone != "" || strings.Join(fates, ", ") != want {
			t.Errorf("%q: %q %q %v, want %s", log, fates, alone, err, want)
		}
	}
}

// The first of two commands does not build or is killed. The second one fails for every mistake.
func TestPlantedWithTwoChecks(t *testing.T) {
	const second = "grep -q 'a < b' a.go"
	for first, want := range map[string]string{second + " || { echo 'p [build failed]'; exit 1; }": unclear, second + " || exit 137": noticed, "true": noticed} {
		tree := t.TempDir()
		if err := os.WriteFile(filepath.Join(tree, "a.go"), []byte(program), 0o600); err != nil {
			t.Fatal(err)
		}
		list := mutants(piece{file: "a.go", first: 1, text: []byte(program), added: map[int]bool{4: true}})
		fates, _, err := (&runner{}).try(t.Context(), ports.CheckIn{Image: "i", Sandbox: &here{}}, tree, list, []string{first, second})
		if err != nil || len(fates) != 1 || fates[0] != want {
			t.Errorf("%s: %q %v, want %s", first, fates, err, want)
		}
		if b, err := os.ReadFile(filepath.Join(tree, "a.go")); err != nil || string(b) != program {
			t.Errorf("the tree is not as it was: %q %v", b, err)
		}
	}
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
