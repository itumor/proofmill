package model

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestLabelSelectsTheWriter(t *testing.T) {
	local := func(name string) config.Model {
		return config.Model{Harness: "opencode", Provider: "openai-compatible", Model: name, URL: "http://localhost:1/v1"}
	}
	docs := local("small")
	docs.Harness = "codex"
	c := &config.Config{Models: map[string]config.Model{"writer": local("large"), "docs": docs},
		Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{
			"labels": map[string]any{"skill:docs": "docs"}, "images": map[string]any{"opencode": "image-large", "codex": "image-small"}}}}}
	for label, want := range map[string][3]string{
		"skill:docs":  {"docs", "openai-compatible/small", "image-small"},
		"skill:other": {"writer", "openai-compatible/large", "image-large"},
		"":            {"writer", "openai-compatible/large", "image-large"},
	} {
		profile, err := c.Writer([]string{"factory", label})
		if err != nil {
			t.Fatal(err)
		}
		w, err := choice{c}.Worker(profile)
		if got := [3]string{profile, w.Model, w.Image}; err != nil || got != want {
			t.Errorf("%q: %v %v, want %v", label, got, err, want)
		}
		// The proxy picks the model by the same name.
		if up, err := Upstream(c, profile); err != nil || "openai-compatible/"+up.Model != want[1] {
			t.Errorf("%q: the proxy got %+v %v", label, up, err)
		}
	}
}
