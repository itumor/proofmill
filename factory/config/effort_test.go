package config

import (
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"
)

func thinks(harness, provider, effort string) string {
	return good + "models:\n  writer: { harness: " + harness + ", provider: " + provider + ", model: m, effort: " + effort + " }\n"
}

func TestEffortIsRefused(t *testing.T) {
	for _, x := range []struct{ harness, provider, effort, want string }{
		{"claude-code", "anthropic", "high", ""},
		{"claude-code", "anthropic", "max", ""},
		{"codex", "openai", "ultra", ""},
		{"claude-code", "anthropic", `"high; id"`, "low, medium, high, xhigh, max"},
		{"claude-code", "anthropic", `"high\n"`, "low, medium, high, xhigh, max"},
		{"claude-code", "anthropic", `""`, "low, medium, high, xhigh, max"},
		{"claude-code", "anthropic", "3", "low, medium, high, xhigh, max"},
		{"codex", "openai", `"$(id)"`, "low, medium, high, xhigh, max, ultra"},
		{"claude-code", "anthropic", "ultra", "low, medium, high, xhigh, max"},
		{"codex", "openai", "hard", "low, medium, high, xhigh, max, ultra"},
		{"opencode", "openai", "high", "opencode takes no effort"},
		{"stub", "stub", "high", "stub takes no effort"},
	} {
		c, err := load(t, thinks(x.harness, x.provider, x.effort))
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = strings.Join(c.Problems(), "\n")
		}
		if (got == "") != (x.want == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s with %s: %q, want %q", x.harness, x.effort, got, x.want)
		}
	}
}

func TestEditEfforts(t *testing.T) {
	file, _ := written(t, two)
	models := map[string]Model{"writer": {Harness: "claude-code", Provider: "anthropic", Model: "m", Key: envKey}}
	set := func(level string) (*Draft, error) {
		return EditEfforts(file, revision(t, file), models, map[string]string{"writer": level})
	}
	for level, want := range map[string]string{"high; id": "low, medium", "ultra": "low, medium", "hard": "low, medium"} {
		if _, err := set(level); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", level, err)
		}
	}
	d, err := set("high")
	c := save(t, file, d, err)
	if c.Efforts["writer"] != "high" || c.SameModels(d.Old) {
		t.Error(c.Efforts)
	}
	// The editor of the models alone keeps the level.
	other := maps.Clone(models)
	other["writer"] = Model{Harness: "claude-code", Provider: "anthropic", Model: "n", Key: envKey}
	d, err = EditModels(file, revision(t, file), other)
	if c = save(t, file, d, err); c.Efforts["writer"] != "high" || c.Models["writer"].Model != "n" {
		t.Error(c.Efforts, c.Models)
	}
	d, err = set("")
	if c = save(t, file, d, err); len(c.Efforts) != 0 {
		t.Error(c.Efforts)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "effort") {
		t.Errorf("the setting stays in the file: %s", b)
	}
}

// The prints of finished work hold the JSON of the models, so it must not change.
func TestNoEffortKeepsThePrint(t *testing.T) {
	const want = `{"writer":{"harness":"codex","provider":"openai","model":"m","url":"","key":""}}`
	c, err := load(t, good+"models:\n  writer: { harness: codex, provider: openai, model: m }\n")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(c.Models); string(b) != want || len(c.Efforts) != 0 {
		t.Errorf("%s %v", b, c.Efforts)
	}
}
