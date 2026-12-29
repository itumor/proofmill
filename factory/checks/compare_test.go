package checks

import (
	"github.com/sortie-ai/sortie/packs"
	"os/exec"
	"strings"
	"testing"
)

// The settings of an environment that is called "test" are no tests, but fixtures of tests are.
func TestEnvironmentIsNoTest(t *testing.T) {
	for file, want := range map[string]bool{
		"envs/test/main.tf": false, "environments/test/values.yaml": false, "inventories/test/hosts": false, "inventories/test/group_vars/all.yml": false,
		"overlays/test/kustomization.yaml": false, "charts/shop/values.test.yaml": false, "test/prod.tfvars": false,
		"tests/data.json": true, "tests/fixtures/order.yaml": true, "test/helper.js": true, "price_test.go": true, "envs/test/check_test.py": true,
		"src/cart.test.js": true, "values.test.js": true, ".proofmill/envs/test/rules.yaml": true, "testdata/envs.json": true,
	} {
		if got := fromBase(file, append(own, packs.UsualTests...)); got != want {
			t.Errorf("%s: from the base: %v, want %v", file, got, want)
		}
	}
}

func TestLost(t *testing.T) {
	for _, c := range []struct{ was, now, want string }{
		{"--- PASS: A\n--- PASS: B\n", "--- PASS: B\n--- PASS: C\n", `"A"`},
		{"ok - a\nok - a\n", "ok - a\n", `"a"`}, // the same name twice
		{"ok - a\n", "ok - b\nok - a\n", ""},
		{"", "", ""},
	} {
		if got := lost(outcome{names: c.now}, outcome{names: c.was}); got != c.want {
			t.Errorf("%q to %q: %q, want %q", c.was, c.now, got, c.want)
		}
	}
}

func TestLostOnlyWhatWasStable(t *testing.T) {
	base, first := outcome{names: "--- PASS: A\n--- PASS: Old\n"}, outcome{names: "--- PASS: A\n--- PASS: New\n"}
	if got := lost(outcome{passed: 1, names: "--- PASS: A\n"}, base, first); got != "" {
		t.Error("a name that only one of two runs had is no lost test:", got)
	}
	if got := lost(outcome{passed: 1, names: "--- PASS: Old\n"}, base, first); got != `"A"` {
		t.Error("lost:", got)
	}
	if got := lost(outcome{passed: 9000}, base, first); got != "" {
		t.Error("names that nobody knows:", got)
	}
}

// The same test has the same name in two runs, whatever its number, time, port or random id.
func TestPassedNames(t *testing.T) {
	const log = `x--- PASS: TestA/http://127.0.0.1:50473 (0.01s)
    --- PASS: TestB/c (1.20s)
test_a (tests.unit.test_a.T.test_a) ... ok
    ok 12 - adds # time=3
ok 13 - later # TODO
tests/a.py::t[0b1c2d3e-0b1c-4b1c-8b1c-0b1c2d3e4f5a] PASSED [ 10%]
`
	out, err := exec.Command("sh", "-c", wrap, "sh", "cat <<'E'\n"+log+"E", "PASS|ok", "WORD", "60", "40960").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	_, rest, _ := strings.Cut(string(out), "WORD ")
	count, names, _ := strings.Cut(rest, "\n")
	if want := "--- PASS: TestA/http://127.0.0.1:#\n--- PASS: TestB/c\ntest_a (T.test_a) ... ok\n    ok - adds\ntests/a.py::t[#] PASSED\n"; count != "5" || strings.Replace(unpack(names), "    ---", "---", 1) != want {
		t.Errorf("%s tests:\n%s", count, unpack(names))
	}
	if unpack("no gzip") != "" {
		t.Error("broken names")
	}
}
