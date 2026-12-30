package autonomy

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestAnotherChainStartsAgain(t *testing.T) {
	id := func(on bool, further map[string][]string, settings map[string]any) string {
		all := map[string]any{"failover": on}
		for k, v := range settings {
			all[k] = v
		}
		return RouteID(&config.Config{
			Models:   map[string]config.Model{"writer": {Model: "a"}, "docs": {Model: "b"}},
			Further:  further,
			Features: map[string]config.Feature{"model_choice": {On: true, Settings: all}},
		}, config.Route{})
	}
	chain := func(role string, names ...string) map[string][]string { return map[string][]string{role: names} }
	alone := id(false, nil, nil)
	for name, got := range map[string]string{"failover without a chain": id(true, nil, nil), "a chain that is off": id(false, chain("writer", "c"), nil),
		"the chain of somebody who does not write": id(true, chain("docs", "c"), nil)} {
		if got != alone {
			t.Errorf("%s loses the trust: %s", name, got)
		}
	}
	with := id(true, chain("writer", "c", "d"), nil)
	if with != id(true, chain("writer", "c", "d"), nil) {
		t.Error("the same chain has two names")
	}
	for name, got := range map[string]string{"no chain": alone, "another model": id(true, chain("writer", "c", "e"), nil),
		"another order": id(true, chain("writer", "d", "c"), nil), "a shorter one": id(true, chain("writer", "c"), nil)} {
		if got == with {
			t.Errorf("%s keeps the trust", name)
		}
	}
	for _, table := range []string{"labels", "profiles"} {
		settings := map[string]any{table: map[string]any{"x": "docs"}}
		if id(true, chain("docs", "c"), settings) == id(true, chain("docs", "d"), settings) {
			t.Errorf("another chain behind %s keeps the trust", table)
		}
	}
}
