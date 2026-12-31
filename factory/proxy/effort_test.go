package proxy

import (
	"strings"
	"testing"
)

func TestEffortPassesTheProxy(t *testing.T) {
	for _, x := range []struct{ provider, path, body, want string }{
		{"anthropic", "/v1/messages", `{"messages":[],"output_config":{"effort":"max"}}`, `"output_config":{"effort":"max"}`},
		{"openai", "/v1/responses", `{"input":"x","reasoning":{"effort":"ultra"}}`, `"reasoning":{"effort":"ultra"}`},
	} {
		m := &Model{up: Upstream{Provider: x.provider, Model: "m"}}
		body, _, err := m.prepare([]byte(x.body), x.path)
		if err != nil || !strings.Contains(string(body), x.want) {
			t.Errorf("%s: %s %v", x.provider, body, err)
		}
	}
	if got := betas([]string{"effort-2025-11-24"}); len(got) != 1 {
		t.Error("the switch of the Anthropic API for the level does not pass")
	}
}
