package cli

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

const spare = sound + `  model_choice: { on: true, prices: { a: { input: 0, output: 0 }, b: { input: 0, output: 0 } } }
models:
  writer: { harness: opencode, provider: openai-compatible, url: "http://127.0.0.1:1/v1", model: a, models: [b] }
  reviewer: { harness: opencode, provider: openai-compatible, url: "http://127.0.0.1:1/v1", model: r }
`

func TestDoctorShowsTheChains(t *testing.T) {
	for text, want := range map[string]string{
		spare: "off, so only the first model of each role works",
		strings.Replace(spare, "prices:", "failover: true, prices:", 1): "on",
	} {
		c, err := config.Load(configured(t, text))
		if err != nil {
			t.Fatal(err)
		}
		lines := []string{"models of the reviewer: openai-compatible/r", "models of the writer: openai-compatible/a, then b", "failover: " + want}
		if got := chainLines(c); !slices.Equal(got, lines) {
			t.Errorf("%q", got)
		}
		if got := problems(t.Context(), c, t.TempDir(), true); len(got) != 0 {
			t.Error(got)
		}
	}
}

// Also while failover is off, so that a person can correct the chain before turning it on.
func TestDoctorRefusesAChain(t *testing.T) {
	for change, want := range map[string]string{"models: [c]": "the price of model c is not known", "models: [r]": "share the model openai-compatible/r"} {
		c, err := config.Load(configured(t, strings.Replace(spare, "models: [b]", change, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(problems(t.Context(), c, t.TempDir(), true), "\n"); !strings.Contains(got, want) {
			t.Errorf("%s: %q", change, got)
		}
	}
}

func TestARunFollowsTheChain(t *testing.T) {
	l, file, log := under(t, spare)
	first := l.newest()
	if err := os.WriteFile(file, []byte(strings.Replace(spare, "models: [b]", "models: [b, a]", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if next := l.newest(); next == first || !slices.Equal(next.Chain("writer"), []string{"a", "b", "a"}) {
		t.Error("the run keeps the old chain")
	}
	if got := actions(t, log); len(got) != 1 || got[0] != "config.used" {
		t.Error(got)
	}
}
