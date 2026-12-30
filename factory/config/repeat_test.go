package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepeatStopLoads(t *testing.T) {
	load := func(line string) (*Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := strings.Replace(baseText, "    pack: [python, ./packs/base]\n", line, 1)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	for line, on := range map[string]bool{"": false, "    repeat_stop: false\n": false, "    repeat_stop: true\n": true, "    auto_mode: true\n": false} {
		c, err := load(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if c.Routes[0].RepeatStop != on {
			t.Errorf("%q: %v", line, c.Routes[0].RepeatStop)
		}
		// Without the switch the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "repeat_stop") != on {
			t.Errorf("%q: %s %v", line, b, err)
		}
	}
	if _, err := load("    repeat_stop: 2\n"); err == nil {
		t.Error("a number is no switch")
	}
}
