package checks

import "testing"

// The settings of an environment that is called "test" are no tests, but fixtures of tests are.
func TestEnvironmentIsNoTest(t *testing.T) {
	for file, want := range map[string]bool{
		"envs/test/main.tf": false, "environments/test/values.yaml": false, "inventories/test/hosts": false, "inventories/test/group_vars/all.yml": false,
		"overlays/test/kustomization.yaml": false, "charts/shop/values.test.yaml": false, "test/prod.tfvars": false,
		"tests/data.json": true, "tests/fixtures/order.yaml": true, "test/helper.js": true, "price_test.go": true, "envs/test/check_test.py": true,
		"src/cart.test.js": true, "values.test.js": true, ".proofmill/envs/test/rules.yaml": true, "testdata/envs.json": true,
	} {
		if got := fromBase(file, append(own, usualTests...)); got != want {
			t.Errorf("%s: from the base: %v, want %v", file, got, want)
		}
	}
}

func TestLost(t *testing.T) {
	for _, c := range []struct{ was, now, want string }{
		{"--- PASS: A\n--- PASS: B\n", "--- PASS: B\n--- PASS: C\n", "--- PASS: A"},
		{"ok - a\nok - a\n", "ok - a\n", "ok - a"}, // the same name twice
		{"ok - a\n", "ok - b\nok - a\n", ""},
		{"", "", ""},
	} {
		if got := lost(outcome{names: c.was}, outcome{names: c.now}); got != c.want {
			t.Errorf("%q to %q: %q, want %q", c.was, c.now, got, c.want)
		}
	}
}
