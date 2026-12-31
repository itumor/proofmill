package model

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func TestListRefusesABadAddress(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	for _, m := range []config.Model{
		{Provider: "openai-compatible"}, {Provider: "openai-compatible", URL: "file:///etc/passwd"},
		{Provider: "anthropic", URL: "http://user:" + "word@" + host}, {Provider: "bedrock", URL: server.URL}, {Provider: "anthropic", URL: "://"},
	} {
		if list, err := List(t.Context(), ListClient(), m, "fake-key"); err == nil || strings.Contains(err.Error(), "word") {
			t.Error(m, list, err)
		}
	}
	// A key that no header can hold must not come back in the error.
	if _, err := List(t.Context(), ListClient(), config.Model{Provider: "anthropic", URL: server.URL}, "fake\nkey"); err == nil || strings.Contains(err.Error(), "fake") {
		t.Error(err)
	}
	if asked != 0 {
		t.Error("the server was asked", asked, "times")
	}
}

func TestPricedNames(t *testing.T) {
	has := func(list []ports.Offer, name string) bool {
		return slices.ContainsFunc(list, func(o ports.Offer) bool { return o.Name == name })
	}
	c := with(config.Model{}, map[string]any{"mine": map[string]any{"input": 1, "output": 2}, "free": map[string]any{"input": 0, "output": 0},
		"wrong": map[string]any{"input": 1}, "gpt-5": map[string]any{"input": 1, "output": 2}})
	for provider, x := range map[string][2]string{ // a name that is there and one that is not
		"anthropic": {"claude-opus-5-5", "gpt-5"}, "openai": {"gpt-5", "claude-opus-5-5"}, "vertex": {"claude-opus-5-5", "gpt-5"},
		"bedrock": {"anthropic.claude-opus-5-5", "gpt-5"}, "openai-compatible": {"free", "gpt-5"},
	} {
		list := Priced(c, provider)
		if !has(list, "mine") || !has(list, x[0]) || has(list, x[1]) || has(list, "wrong") || has(list, "free") != (provider == "openai-compatible") || len(list) > maxNames {
			t.Errorf("%s: %d %v", provider, len(list), list)
		}
		for _, o := range list {
			if !HasPrice(c, provider, o.Name) {
				t.Error(provider, "has no price for", o.Name)
			}
		}
	}
}
