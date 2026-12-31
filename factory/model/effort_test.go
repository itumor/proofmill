package model

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func TestEffortInTheCommand(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_KEY", "x")
	for _, x := range []struct{ harness, provider, effort, want string }{
		{"claude-code", "anthropic", "high", ` --effort 'high'`},
		{"codex", "openai", "ultra", ` -c 'model_reasoning_effort="ultra"' "$task"`},
		{"claude-code", "anthropic", "", ""},
		{"codex", "openai", "", ""},
	} {
		c := with(config.Model{Harness: x.harness, Provider: x.provider, Model: "m", Key: "env:PROOFMILL_TEST_KEY"}, map[string]any{"m": map[string]any{"input": 1, "output": 2}})
		c.Features["model_choice"].Settings["images"] = map[string]any{"claude-code": "own"}
		if x.effort != "" {
			c.Efforts = map[string]string{"writer": x.effort}
		}
		m, ok, err := ports.One[ports.Models](ports.Env{Config: c}, "model_choice")
		if err != nil || !ok {
			t.Fatal(err)
		}
		w, err := m.Worker("writer")
		if err != nil {
			t.Fatal(x, err)
		}
		script := strings.Join(w.Command, "\n")
		if x.want == "" && strings.Contains(script, "effort") || !strings.Contains(script, x.want) {
			t.Errorf("%+v: %s", x, script)
		}
		c.Efforts = map[string]string{"writer": "high; id"}
		if w, err := m.Worker("writer"); err == nil {
			t.Error("a level reached the shell unchecked:", w.Command)
		}
	}
	for _, bad := range [][2]string{{"claude-code", "high; id"}, {"claude-code", "ultra"}, {"codex", "hard"}, {"opencode", "high"}} {
		if script, err := harness(config.Model{Harness: bad[0], Provider: "openai", Model: "m"}, bad[1]); err == nil {
			t.Error(bad, script)
		}
	}
}
