package model

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

// pair has a writer with a second model.
func pair(provider string, settings map[string]any) *config.Config {
	settings["on"] = true
	return &config.Config{
		Models:   map[string]config.Model{"writer": {Harness: "opencode", Provider: provider, Model: "a", URL: "http://localhost:1/v1"}},
		Further:  map[string][]string{"writer": {"b"}},
		Features: map[string]config.Feature{"model_choice": {On: true, Settings: settings}},
	}
}

func TestFailoverIsOffByDefault(t *testing.T) {
	prices := map[string]any{"a": map[string]any{"input": 1, "output": 2}, "b": map[string]any{"input": 3, "output": 4}}
	for name, settings := range map[string]map[string]any{"not set": {"prices": prices}, "false": {"prices": prices, "failover": false}, "no price": {}} {
		if up, err := Upstream(pair("openai-compatible", settings), "writer"); err != nil || up.Model != "a" || len(up.Next) != 0 {
			t.Errorf("%s: %+v %v", name, up, err)
		}
	}
	up, err := Upstream(pair("openai-compatible", map[string]any{"prices": prices, "failover": true}), "writer")
	if err != nil || up.Model != "a" || len(up.Next) != 1 || up.Next[0].Model != "b" || up.Next[0].Price.Input != 3 || up.Next[0].Price.Output != 4 {
		t.Errorf("on: %+v %v", up, err)
	}
}

func TestEveryModelOfAChainNeedsAPrice(t *testing.T) {
	price := func(in, out int) map[string]any { return map[string]any{"input": in, "output": out} }
	for name, x := range map[string]struct {
		provider string
		prices   map[string]any
		want     string // the model that is named
	}{
		"both":               {"openai", map[string]any{"a": price(1, 1), "b": price(1, 1)}, ""},
		"not the second":     {"openai", map[string]any{"a": price(1, 1)}, "model b"},
		"free at a provider": {"openai", map[string]any{"a": price(1, 1), "b": price(0, 0)}, "model b"},
		"own and free":       {"openai-compatible", map[string]any{"a": price(0, 0), "b": price(0, 0)}, ""},
		"own and unknown":    {"openai-compatible", map[string]any{"a": price(0, 0)}, "model b"},
		"not the first":      {"openai-compatible", map[string]any{"b": price(1, 1)}, "model a"},
	} {
		got := strings.Join(Unpriced(pair(x.provider, map[string]any{"prices": x.prices})), "\n")
		if (got == "") != (x.want == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: %q", name, got)
		}
		if _, err := Upstream(pair(x.provider, map[string]any{"prices": x.prices, "failover": true}), "writer"); (err == nil) != (x.want == "") {
			t.Errorf("%s: with failover: %v", name, err)
		}
	}
	c := pair("openai", map[string]any{})
	c.Further = nil
	if got := Unpriced(c); len(got) != 0 {
		t.Error("a single model is looked at elsewhere:", got)
	}
}
