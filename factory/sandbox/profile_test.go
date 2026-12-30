package sandbox

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestProfileUpstream(t *testing.T) {
	t.Setenv("PROFILE_TEST_USUAL", "fake-usual")
	t.Setenv("PROFILE_TEST_SPECIAL", "fake-special")
	c := &core{spent: map[string]float64{}, cfg: &config.Config{Models: map[string]config.Model{
		"writer":      {Provider: "openai-compatible", URL: "http://localhost:1/v1", Model: "usual", Key: "env:PROFILE_TEST_USUAL"},
		"docs-writer": {Provider: "openai-compatible", URL: "http://localhost:2/v1", Model: "special", Key: "env:PROFILE_TEST_SPECIAL"},
	}}}
	for role, want := range map[string][3]string{
		"":            {"usual", "http://localhost:1/v1", "fake-usual"},
		"docs-writer": {"special", "http://localhost:2/v1", "fake-special"},
	} {
		p, err := c.way(ports.Run{Role: "writer", ModelRole: role, Limits: contract.Limits{USD: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if got := [3]string{p.Model.Model, p.Model.URL, p.Model.Key}; got != want {
			t.Errorf("%q: %v", role, got)
		}
	}
}
