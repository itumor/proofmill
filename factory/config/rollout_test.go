package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRolloutSteps(t *testing.T) {
	load := func(rollout string) (*Config, error) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := strings.Replace(baseText, "features:\n", "features:\n  rollout: "+rollout+"\n", 1)
		if !strings.Contains(text, "rollout: "+rollout) {
			t.Fatal("the base text has no features")
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(file)
	}
	found := func(rollout string) (out []string) {
		t.Helper()
		c, err := load(rollout)
		if err != nil {
			t.Fatal(rollout, err)
		}
		for _, p := range c.Problems() {
			if strings.HasPrefix(p, "Rollout ") {
				out = append(out, p)
			}
		}
		return out
	}
	for _, x := range []struct {
		rollout string
		want    []string
	}{
		{"{}", nil},
		{"{ on: false, steps: [] }", nil},
		{"{ steps: [{ share: 100 }] }", nil},
		{"{ steps: [{ share: 10 }, { share: 50 }, { share: 100 }] }", nil},
		{"{ on: true, steps: [{ share: 0.5 }, { share: 100 }] }", nil},
		{"{ steps: [{ share: 10 }, { share: 5 }, { share: 100 }] }", []string{"Rollout step 2 has a share of 5%, but it must be above the 10% of step 1."}},
		{"{ on: true, steps: [{ share: 10 }, { share: 10 }, { share: 100 }] }", []string{"Rollout step 2 has a share of 10%, but it must be above the 10% of step 1."}},
		{"{ steps: [{ share: 10 }, { share: 50 }] }", []string{"Rollout ends at 50%, but the last step must be 100%."}},
		{"{ steps: [{ share: 0 }, { share: 100 }] }", []string{"Rollout step 1 has a share of 0%, but a share must be above 0% and at most 100%."}},
		{"{ steps: [{ share: 10 }, { share: 101 }] }", []string{"Rollout step 2 has a share of 101%, but a share must be above 0% and at most 100%."}},
		{"{ on: true }", []string{"Rollout is on, but it has no steps."}},
		{"{ on: true, steps: [] }", []string{"Rollout is on, but it has no steps."}},
	} {
		if got := found(x.rollout); !slices.Equal(got, x.want) {
			t.Errorf("%s: %q, want %q", x.rollout, got, x.want)
		}
	}
	for _, rollout := range []string{"{ steps: [{}] }", "{ steps: [10, 100] }", "{ steps: [{ share: ten }] }", "{ provider: builtin }", "{ steps: [{ share: 100, wait: 5 }] }"} {
		if _, err := load(rollout); err == nil || !strings.Contains(err.Error(), "rollout") {
			t.Errorf("%s: %v", rollout, err)
		}
	}
}

func TestRolloutIsOffByDefault(t *testing.T) {
	c := &Config{}
	if c.Feature("rollout").On || len(c.Rollout()) > 0 {
		t.Error("rollout is on without a setting")
	}
}
