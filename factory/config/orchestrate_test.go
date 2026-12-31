package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOrchestrateIsOffByDefault(t *testing.T) {
	load := func(line string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		if err := os.WriteFile(file, []byte(strings.Replace(baseText, "    pack: [python, ./packs/base]\n", line, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	for line, on := range map[string]bool{"": false, "    orchestrate: false\n": false, "    orchestrate: true\n": true,
		"    auto_mode: true\n": false, "    mode: dark\n": false} {
		c, err := load(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if c.Routes[0].Orchestrate != on {
			t.Errorf("%q: %v", line, c.Routes[0].Orchestrate)
		}
		// Without the switch the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "orchestrate") != on {
			t.Errorf("%q: %s %v", line, b, err)
		}
		// The order comes from the audit log.
		c.Unsafe = true
		c.Features = map[string]Feature{"audit": {}}
		if told := slices.ContainsFunc(c.Problems(), func(s string) bool { return strings.Contains(s, "orchestrate") }); told != on {
			t.Errorf("%q without a log: %q", line, c.Problems())
		}
	}
	if _, err := load("    orchestrate: 2\n"); err == nil {
		t.Error("a number is no switch")
	}
}
