package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBaselineTestCanBeTurnedOff(t *testing.T) {
	for line, on := range map[string]bool{"": true, "    baseline_test: true\n": true, "    baseline_test: false\n": false, "    auto_mode: true\n    baseline_test: false\n": false} {
		c, err := loadKeepBoth(t, line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if c.Routes[0].Baseline() != on {
			t.Errorf("%q: %v", line, c.Routes[0].Baseline())
		}
		// Without the setting the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "baseline_test") != strings.Contains(line, "baseline_test") {
			t.Errorf("%q: %s %v", line, b, err)
		}
	}
	if _, err := loadKeepBoth(t, "    baseline_test: later\n"); err == nil {
		t.Error("a word is no switch")
	}
}
