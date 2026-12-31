package checks

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// host really runs the wrapped command, without a container.
type host struct{}

func (host) Ready(context.Context, string) error { return nil }
func (host) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	c := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: c.ProcessState.ExitCode(), Log: string(out)}, nil
}

// goPack is the pack go without its script, which needs the /tmp of a container for itself.
var goPack = packs.Pack{Name: "go", When: []string{"go.mod"}, Restore: []string{"*_test.go", "testdata/"},
	Tests: []packs.Test{{Name: "go test", Run: `[ -z "$(find . -name '*.go')" ] || go test -count=1 -v ./...`, Passed: "--- PASS: ", Files: []string{"*.go"}}}}

// linePack finds a test in each file check.*.test.sh.
var linePack = packs.Pack{Name: "sh", When: []string{"*.sh"}, Restore: []string{"*.test.sh"},
	Tests: []packs.Test{{Name: "sh test", Run: `for f in *.test.sh; do [ -e "$f" ] || continue; sh "$f" && echo "ok 1 - $f" || { echo "not ok 1 - $f"; exit 1; }; done`, Passed: "^ok ", Files: []string{"*.sh"}}}}

func counter(p ...packs.Pack) tests {
	return tests{runner: &runner{packs: p, limits: contract.Limits{TimeoutS: grace + 120}, base: map[string]outcome{}}}
}

const goMod = "module example.com/app\n\ngo 1.21\n"

func TestABaselineThatCannotFailIsRefused(t *testing.T) {
	t.Parallel()
	const code = "package app\n\nimport \"errors\"\n\nfunc Max(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn b\n}\n\nfunc Add(a, b int) (int, error) {\n\treturn a + b, nil\n}\n\nvar Err = errors.New(\"no\")\n"
	test := func(body string) map[string]string {
		return map[string]string{"app_test.go": "package app\n\nimport \"testing\"\n\nfunc TestApp(t *testing.T) {\n" + body + "\n}\n"}
	}
	max := test("\tif Max(2, 1) != 2 {\n\t\tt.Fatal(\"wrong\")\n\t}")
	reads := map[string]string{"app_test.go": "package app\n\nimport (\n\t\"os\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestApp(t *testing.T) {\n\tb, err := os.ReadFile(\"go.mod\")\n\tif err != nil || !strings.HasPrefix(string(b), \"module example.com/app\\n\") {\n\t\tt.Fatal(\"wrong\", err)\n\t}\n}\n"}
	repo := map[string]string{"go.mod": goMod, "app.go": code, "README.md": "# app\n"}
	for name, c := range map[string]struct {
		pack         packs.Pack
		base, change map[string]string
		result, says string
	}{
		"it checks a comparison":                           {goPack, repo, max, "passed", "fails when the rest"},
		"it checks code without a comparison":              {goPack, repo, test("\tif n, _ := Add(2, 1); n != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}"), "passed", "fails when the rest"},
		"it checks nothing":                                {goPack, repo, test("\tif 1 != 1 {\n\t\tt.Fatal(\"never\")\n\t}"), "failed", "cannot fail"},
		"it calls the code and drops the end":              {goPack, repo, test("\t_ = Max(2, 1)"), "failed", "cannot fail"},
		"it reads the only file there is":                  {goPack, map[string]string{"go.mod": goMod}, reads, "passed", "fails when the rest"},
		"no code, and it checks nothing":                   {goPack, map[string]string{"go.mod": goMod}, test("\tt.Log(\"fine\")"), "failed", "cannot fail"},
		"no test in the new file":                          {goPack, repo, map[string]string{"app_test.go": "package app\n"}, "failed", "bring no test"},
		"it changes the code too":                          {goPack, repo, map[string]string{"app_test.go": max["app_test.go"], "README.md": "# other\n"}, "failed", `touches "README.md"`},
		"another language":                                 {linePack, map[string]string{"app.sh": "echo yes\n"}, map[string]string{"app.test.sh": "[ \"$(sh app.sh)\" = yes ]\n"}, "passed", "fails when the rest"},
		"another language, nothing":                        {linePack, map[string]string{"app.sh": "echo yes\n"}, map[string]string{"app.test.sh": "true\n"}, "failed", "cannot fail"},
		"it checks nothing, and a variable needs the code": {goPack, map[string]string{"go.mod": goMod, "app.go": "package app\n\nvar reg = newRegistry()\n\nfunc newRegistry() map[string]int { return map[string]int{} }\n"}, test(""), "failed", "cannot fail"},
		"it checks nothing, and init needs the code":       {goPack, map[string]string{"go.mod": goMod, "app.go": "package app\n\nvar n int\n\nfunc init() { n = must(1) }\n\nfunc must(a int) int {\n\tif a != 1 {\n\t\tpanic(a)\n\t}\n\treturn a\n}\n"}, test(""), "failed", "cannot fail"},
		"it checks nothing, and TestMain needs the code":   {goPack, repo, map[string]string{"app_test.go": "package app\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif n, _ := Add(1, 1); n != 2 {\n\t\tos.Exit(1)\n\t}\n\tos.Exit(m.Run())\n}\n\nfunc TestApp(t *testing.T) {}\n"}, "failed", "cannot fail"},
		"it checks code that a variable needs too":         {goPack, map[string]string{"go.mod": goMod, "app.go": "package app\n\nvar two = Add(1, 1)\n\nfunc Add(a, b int) int { return a + b }\n"}, test("\tif Add(two, 1) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}"), "passed", "fails when the rest"},
		"the code ends the program":                        {goPack, map[string]string{"go.mod": goMod, "app.go": "package app\n\nimport \"os\"\n\nfunc Run(n int) {\n\tif n > 1 {\n\t\tos.Exit(3)\n\t}\n}\n"}, test("\tRun(1)"), "skipped", "a person has to see"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := ports.CheckIn{Clone: patched(t, c.base, c.change), Image: "i", Sandbox: host{}, Baseline: true,
				Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "file", Command: "ls | grep test"}}}}
			r := counter(c.pack)
			out, _, err := r.Check(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			e := line(t, out, baselineName)
			if e.Result != c.result || !strings.Contains(e.Summary, c.says) {
				t.Errorf("%+v, want %s with %q", e, c.result, c.says)
			}
			if name == "it checks nothing" && (!strings.Contains(e.Log, "a > b -> !(a > b)") || !strings.Contains(e.Log, "Add panics")) {
				t.Errorf("the writer does not learn what was broken: %q", e.Log)
			}
			in.Baseline = false // control: a normal change is not judged like this
			if out, _, err = r.Check(t.Context(), in); err != nil || slices.ContainsFunc(out, func(e contract.Evidence) bool { return e.Name == baselineName }) {
				t.Errorf("%v %+v", err, out)
			}
		})
	}
}

func TestSpoilLeavesWhatATestNeedsToStart(t *testing.T) {
	src := "package p\n\nvar ready = make2()\n\nfunc init() { ok = 1 < 2 }\n\nfunc loop(n int) (s int) {\n\tfor i := 0; i < n; i++ {\n\t\ts += i\n\t}\n\treturn\n}\n"
	out, said := spoilGo([]byte(src), "try0")
	if s := string(out); !strings.Contains(s, "ok = 1 < 2") || !strings.Contains(s, "i < n;") || !strings.Contains(s, "(s int) { if try0() { panic(") || len(said) != 1 {
		t.Errorf("%s\n%q", s, said)
	}
	if out, said := spoilGo([]byte("package p\nfunc {"), "try0"); string(out) != "package p\nfunc {" || said != nil {
		t.Errorf("code that nobody can read: %q %q", out, said)
	}
	if out, said := spoilGo([]byte("package p\n"), "try0"); string(out) != "package p\n" || said != nil {
		t.Errorf("code without a function: %q %q", out, said)
	}
	used := map[string][]byte{"go.mod": []byte(goMod), "a.go": []byte("package a\n\nimport _ \"example.com/app/b\"\n")}
	if _, said := spoilModule("go.mod", used); said != nil {
		t.Error("the code would not build:", said)
	}
	if got := string(spoilPackage([]byte(`{"name":"app","type":"module","scripts":{"a":"b"}}`))); !strings.Contains(got, `"type":"module"`) || strings.Contains(got, "app") {
		t.Error(got)
	}
}

func TestCountSaysWhatEachPackFinds(t *testing.T) {
	t.Parallel()
	uncounted := packs.Pack{Name: "helm", Tests: []packs.Test{{Name: "lint", Run: "true"}}}
	roots := packs.Pack{Name: "tofu", Tests: []packs.Test{{Name: "validate", Run: "true", Passed: "^checked$"}}}
	for name, c := range map[string]struct {
		base map[string]string
		want []ports.Counted
	}{
		"no test":     {map[string]string{"go.mod": goMod}, []ports.Counted{{Pack: "go", Test: "go test", Files: goPack.Restore}, {Pack: "tofu", Test: "validate"}}},
		"a test":      {map[string]string{"go.mod": goMod, "a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(*testing.T) {}\n"}, []ports.Counted{{Pack: "go", Test: "go test", Passed: 1, Files: goPack.Restore}, {Pack: "tofu", Test: "validate"}}},
		"does not go": {map[string]string{"go.mod": goMod, "a_test.go": "package a\n\nfunc {\n"}, []ports.Counted{{Pack: "go", Test: "go test", Exit: 1, Files: goPack.Restore}, {Pack: "tofu", Test: "validate"}}},
		"another":     {map[string]string{"README.md": "# a\n"}, []ports.Counted{{Pack: "tofu", Test: "validate"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := counter(goPack, uncounted, roots).Count(t.Context(), ports.CheckIn{Clone: patched(t, c.base, nil), Image: "i", Sandbox: host{}})
			if err != nil || !slices.EqualFunc(got, c.want, func(a, b ports.Counted) bool {
				return a.Pack == b.Pack && a.Test == b.Test && a.Passed == b.Passed && (a.Exit == 0) == (b.Exit == 0) && slices.Equal(a.Files, b.Files)
			}) {
				t.Errorf("%+v, %v, want %+v", got, err, c.want)
			}
		})
	}
}

func TestSpoiledGoCodeStillBuilds(t *testing.T) {
	t.Parallel()
	const code = `package app // a comment

import "strings"

type yes bool

type list[T comparable] []T

func (l list[T]) Has(x T) (found bool) {
	for i := 0; i < len(l) && !found; i++ {
		found = l[i] == x
	}
	return
}

func Mix(a, b int, s string) (out yes, err error) {
	const big = 1 < 2
	switch {
	case a > b && (b >= 0 || s == ""):
		out = a != b
	case big:
		f := func() bool { return strings.TrimSpace(s) ==
			"x" }
		out = yes(f())
	}
	if v := a < b; v {
		return !out, err
	}
	return out, nil
}
`
	const test = "package app\n\nimport \"testing\"\n\nfunc TestHas(t *testing.T) {\n\tif !(list[int]{1, 2}).Has(1) {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n\nfunc TestMix(t *testing.T) {\n\tif out, _ := Mix(2, 1, \"\"); !out {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"
	in := ports.CheckIn{Clone: patched(t, map[string]string{"go.mod": goMod, "app.go": code, "more.go": "package app\n\nfunc More() {}\n"}, map[string]string{"app_test.go": test}), Image: "i", Sandbox: host{}, Baseline: true,
		Plan: contract.Plan{AcceptanceChecks: []contract.Check{{Name: "file", Command: "ls | grep test"}}}}
	out, _, err := counter(goPack).Check(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if e := line(t, out, baselineName); e.Result != "passed" {
		t.Errorf("%+v", e)
	}
}

func TestAFileThatDoesNotLoadIsNoFailedTest(t *testing.T) {
	for l, want := range map[string]bool{
		"":                                     false,
		"FAIL\texample.com/app [build failed]": false,
		"not ok 1 - /work/app.test.js":         false,
		"not ok 1 - src/app.test.mts":          false,
		"ERROR tests/test_app.py":              false,
		"ERROR tests/test_app.py - SyntaxError: invalid syntax":            false,
		"ERROR: test_app (unittest.loader._FailedTest.test_app)":           false,
		"--- FAIL: TestApp (0.00s)":                                        true,
		"not ok 1 - adds two numbers":                                      true,
		"    not ok 2 - adds":                                              true,
		"FAILED tests/test_app.py::test_add - assert 1 == 2":               true,
		"ERROR tests/test_app.py::test_add - ValueError":                   true,
		"FAIL: test_add (test_app.App.test_add)":                           true,
		"not ok 1 - /work/app.test.js\nnot ok 2 - adds":                    true,
		"ERROR tests/test_a.py\nFAILED tests/test_b.py::test_b - assert 0": true,
	} {
		if got := testFailed(l); got != want {
			t.Errorf("%q: %v, want %v", l, got, want)
		}
	}
}
