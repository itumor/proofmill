package autonomy

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestLabelsStartTrustAgain(t *testing.T) {
	route := config.Route{}
	route.To.Connection = "forge"
	id := func(docs string, labels map[string]any) string {
		return RouteID(&config.Config{
			Models:   map[string]config.Model{"writer": {Harness: "codex", Provider: "openai", Model: "large"}, "docs": {Harness: "codex", Provider: "openai", Model: docs}},
			Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{"labels": labels}}},
		}, route)
	}
	table := map[string]any{"skill:docs": "docs"}
	// This text is in the logs of today. When it changes, all trust is lost.
	const old = `[{"connection":"","query":"","labels":null},"forge",null,"",null,"codex","openai","large"]`
	for name, got := range map[string]string{"no table": id("small", nil), "another unused model": id("other", nil), "an empty table": id("small", map[string]any{})} {
		if got != old {
			t.Errorf("%s: %s", name, got)
		}
	}
	with := id("small", table)
	if with != id("small", table) {
		t.Error("the same table has two names")
	}
	for name, got := range map[string]string{"no table": old, "another model": id("other", table), "another label": id("small", map[string]any{"docs": "docs"}),
		"another profile": id("small", map[string]any{"skill:docs": "writer"})} {
		if got == with {
			t.Errorf("%s keeps the trust", name)
		}
	}
	if connection(with) != "forge" {
		t.Error("the connection is lost:", with)
	}
}

func TestProfilesOfAPlanStartTrustAgain(t *testing.T) {
	id := func(docs string, settings map[string]any) string {
		return RouteID(&config.Config{
			Models:   map[string]config.Model{"writer": {Harness: "codex", Provider: "openai", Model: "large"}, "docs": {Harness: "codex", Provider: "openai", Model: docs}},
			Features: map[string]config.Feature{"model_choice": {On: true, Settings: settings}},
		}, config.Route{})
	}
	table := map[string]any{"guides": "docs"}
	with := id("small", map[string]any{"profiles": table})
	for name, got := range map[string]string{"no table": id("small", nil), "another model": id("other", map[string]any{"profiles": table}),
		"another name": id("small", map[string]any{"profiles": map[string]any{"manual": "docs"}}), "the same table for labels": id("small", map[string]any{"labels": table})} {
		if got == with {
			t.Errorf("%s keeps the trust", name)
		}
	}
	if id("small", map[string]any{"profiles": map[string]any{}}) != id("small", nil) {
		t.Error("an empty table loses the trust")
	}
}
