package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplaceEmptyChecksIsOffByDefault(t *testing.T) {
	load := func(line string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		if err := os.WriteFile(file, []byte(strings.Replace(baseText, "    pack: [python, ./packs/base]\n", line, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	for line, on := range map[string]bool{"": false, "    replace_empty_checks: false\n": false, "    replace_empty_checks: true\n": true,
		"    auto_mode: true\n": false, "    mode: dark\n": false} {
		c, err := load(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if c.Routes[0].ReplaceEmptyChecks != on {
			t.Errorf("%q: %v", line, c.Routes[0].ReplaceEmptyChecks)
		}
		// Without the switch the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "replace_empty_checks") != on {
			t.Errorf("%q: %s %v", line, b, err)
		}
	}
	if _, err := load("    replace_empty_checks: 2\n"); err == nil {
		t.Error("a number is no switch")
	}
}
