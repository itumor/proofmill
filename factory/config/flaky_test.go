package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlakyLoads(t *testing.T) {
	for value, ok := range map[string]bool{"flaky: true": true, "flaky: false": true, "flaky: 3": false, "flakey: true": false, "mutants: true": true, "mutants: 8": false} {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		if err := os.WriteFile(file, []byte(strings.Replace(baseText, "features:\n", "features:\n  tests: { on: true, "+value+" }\n", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(file); (err == nil) != ok {
			t.Errorf("%s: %v", value, err)
		}
	}
}
