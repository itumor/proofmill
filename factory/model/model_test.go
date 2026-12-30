package model

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func with(m config.Model, prices map[string]any) *config.Config {
	return &config.Config{Models: map[string]config.Model{"writer": m},
		Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{"prices": prices}}}}
}

func TestRefusedBeforeAJobStarts(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_KEY", "FAKE-"+"key")
	good := config.Model{Harness: "opencode", Provider: "anthropic", Model: "new-model", Key: "env:PROOFMILL_TEST_KEY"}
	price := func(p map[string]any) map[string]any { return map[string]any{"new-model": p} }
	change := func(f func(*config.Model)) config.Model { m := good; f(&m); return m }
	for name, c := range map[string]struct {
		m      config.Model
		prices map[string]any
		say    string // empty: accepted
	}{
		"good":             {good, price(map[string]any{"input": 1, "output": 2}), ""},
		"unknown price":    {good, nil, "price"},
		"wrong name":       {good, price(map[string]any{"input_usd": 1, "output": 2}), "needs input and output"},
		"no output":        {good, price(map[string]any{"input": 1}), "needs input and output"},
		"null":             {good, map[string]any{"new-model": nil}, "needs input and output"},
		"negative":         {good, price(map[string]any{"input": 1, "output": 2, "cache_read": -1}), "below zero"},
		"free":             {good, price(map[string]any{"input": 0, "output": 0}), "price"},
		"no key":           {change(func(m *config.Model) { m.Key = "" }), price(map[string]any{"input": 1, "output": 2}), "key"},
		"key not set":      {change(func(m *config.Model) { m.Key = "env:PROOFMILL_TEST_NOT_SET" }), price(map[string]any{"input": 1, "output": 2}), "PROOFMILL_TEST_NOT_SET"},
		"local, no price":  {change(func(m *config.Model) { m.Provider, m.URL, m.Key = "openai-compatible", "http://localhost:1/v1", "" }), nil, ""},
		"local, no url":    {change(func(m *config.Model) { m.Provider, m.Key = "openai-compatible", "" }), nil, "url"},
		"bedrock, no area": {change(func(m *config.Model) { m.Provider, m.URL = "bedrock", "https://x.test" }), price(map[string]any{"input": 1, "output": 2}), "region"},
		"no image":         {change(func(m *config.Model) { m.Harness = "claude-code" }), price(map[string]any{"input": 1, "output": 2}), "image"},
	} {
		_, err := choice{with(c.m, c.prices)}.Worker("writer")
		if (err == nil) != (c.say == "") || err != nil && !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (choice{with(good, nil)}).Worker("judge"); err == nil {
		t.Error("a role without a model got a worker")
	}
}

// The harness is replaced by a program that prints its arguments.
func TestNoModelNameBecomesACommand(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"opencode", "codex", "claude"} {
		os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf '<%s>' \"$@\"\n"), 0o700)
	}
	for _, name := range []string{"x'; touch " + dir + "/broken; '", "$(touch " + dir + "/broken)", "`touch " + dir + "/broken`", "a\ntouch " + dir + "/broken\n", `"\`} {
		for _, h := range []string{"opencode", "codex", "claude-code"} {
			script, err := harness(config.Model{Harness: h, Provider: "openai-compatible", Model: name})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", prompt+strings.ReplaceAll(script, "/work/codex", dir+"/home"), "harness")
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if _, bad := os.Stat(filepath.Join(dir, "broken")); err != nil || bad == nil || !strings.Contains(string(out), name) {
				t.Errorf("%s with %q: %v %s", h, name, err, out)
			}
		}
	}
}

// The transcript is copied only when somebody wants it, and the harness still says how it ended.
func TestClaudeCodeLeavesItsTranscript(t *testing.T) {
	script, err := harness(config.Model{Harness: "claude-code", Provider: "anthropic", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for want, there := range map[string]bool{"": false, "1": true} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "uuid"), []byte("one-id\n"), 0o600)
		os.WriteFile(filepath.Join(dir, "claude"), []byte(`#!/bin/sh
while [ "$1" != --session-id ]; do shift; done
mkdir -p "$HOME/.claude/projects/-work-src"; echo talk > "$HOME/.claude/projects/-work-src/$2.jsonl"; echo old > "$HOME/.claude/projects/-work-src/other.jsonl"
exit 7
`), 0o700)
		cmd := exec.Command("sh", "-c", prompt+strings.NewReplacer("/proc/sys/kernel/random/uuid", dir+"/uuid", "/work/proofmill-transcript.jsonl", dir+"/transcript").Replace(script), "harness")
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "TRANSCRIPT=" + want}
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != 7 {
			t.Errorf("exit code %d: %s", cmd.ProcessState.ExitCode(), out)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "transcript")); (err == nil) != there || there && string(b) != "talk\n" {
			t.Errorf("TRANSCRIPT=%q: %q %v", want, b, err)
		}
	}
}

// Codex reads skills, memories, rules and a login from CODEX_HOME. In a job it holds the settings of
// Proofmill and nothing else, whatever the image or the environment brings along.
func TestCodexStartsWithAnEmptyHome(t *testing.T) {
	dir := t.TempDir()
	person, home := filepath.Join(dir, ".codex"), filepath.Join(dir, "work")
	for _, name := range []string{"auth.json", "config.toml", "AGENTS.md", "skills/mine/SKILL.md", "memories/note.md", "rules/default.rules"} {
		os.MkdirAll(filepath.Dir(filepath.Join(person, name)), 0o700)
		os.WriteFile(filepath.Join(person, name), []byte("of a person"), 0o600)
	}
	os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\necho \"$CODEX_HOME\"\ncd \"$CODEX_HOME\" && find . -type f && cat config.toml\n"), 0o700)
	for _, provider := range []string{"openai", "openai-compatible"} {
		script, err := harness(config.Model{Harness: "codex", Provider: provider, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", prompt+strings.ReplaceAll(script, "/work/codex", home), "harness")
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "CODEX_HOME=" + person, "PROOFMILL_MODEL_URL=http://proxy.test"}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), home+"\n./config.toml\nmodel_provider = \"proofmill\"\n") {
			t.Errorf("%s: %v %s", provider, err, out)
		}
		if strings.Contains(string(out), "of a person") || !strings.Contains(string(out), `base_url = "http://proxy.test/v1"`) {
			t.Errorf("%s: %s", provider, out)
		}
	}
}
