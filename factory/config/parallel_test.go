package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSideBySideSettings(t *testing.T) {
	const file = `version: 1
connections:
  gh: { type: github, token: "env:T" }
routes:
  - from: { connection: gh, labels: [a] }
    to: { connection: gh, repos: [a/one] }
%ROUTE%%SECOND%features:
  sandbox: { on: true }
%SCHEDULER%`
	const second = `  - from: { connection: gh, labels: [b] }
    to: { connection: gh, repos: [a/two] }
`
	load := func(route, more, scheduler string) (*Config, error) {
		name := filepath.Join(t.TempDir(), "factory.yaml")
		text := strings.NewReplacer("%ROUTE%", route, "%SECOND%", more, "%SCHEDULER%", scheduler).Replace(file)
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(name)
	}
	for _, x := range []struct {
		more, scheduler string
		on              bool
	}{
		{second, "", false},
		{second, "  scheduler: { on: true }\n", false},
		{second, "  scheduler: { on: true, side_by_side: false }\n", false},
		{second, "  scheduler: { on: true, side_by_side: true }\n", true},
		{second, "  scheduler: { on: false, side_by_side: true }\n", false},
		{"", "  scheduler: { on: true, side_by_side: true }\n", false}, // one project shares with nobody
	} {
		c, err := load("", x.more, x.scheduler)
		if err != nil {
			t.Fatalf("%q: %v", x.scheduler, err)
		}
		if c.SideBySide() != x.on {
			t.Errorf("%q with %d projects: %v", x.scheduler, len(c.Routes), c.SideBySide())
		}
		// Without the number the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || c.Routes[0].Parallel != 0 || strings.Contains(string(b), "parallel") {
			t.Errorf("%s %v", b, err)
		}
	}
	if c, err := load("    parallel: 2\n", second, ""); err != nil || c.Routes[0].Parallel != 2 || c.Routes[1].Parallel != 0 {
		t.Error("the places of a project are not read:", err)
	}
	for _, wrong := range []string{"0", "-1", "1.5", "none", "true"} {
		if _, err := load("    parallel: "+wrong+"\n", second, ""); err == nil {
			t.Errorf("parallel: %s is taken", wrong)
		}
	}
	for _, wrong := range []string{"1", `"yes"`} {
		if _, err := load("", second, "  scheduler: { on: true, side_by_side: "+wrong+" }\n"); err == nil {
			t.Errorf("side_by_side: %s is taken", wrong)
		}
	}
}
