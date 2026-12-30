package model

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestProfileWorker(t *testing.T) {
	local := func(name string) config.Model {
		return config.Model{Harness: "opencode", Provider: "openai-compatible", URL: "http://localhost:1/v1", Model: name}
	}
	c := with(local("usual"), nil)
	c.Models["docs-writer"] = local("special")
	c.Features["model_choice"].Settings["profiles"] = map[string]any{"docs": "docs-writer"}
	for profile, want := range map[string]string{"": "openai-compatible/usual", "docs": "openai-compatible/special"} {
		role, err := c.ProfileRole(profile)
		if err != nil {
			t.Fatal(err)
		}
		if w, err := (choice{c}).Worker(role); err != nil || w.Model != want {
			t.Errorf("%q: %+v %v", profile, w, err)
		}
	}
	if role, err := c.ProfileRole("handbook"); err == nil {
		t.Error("a name outside the table got the role", role)
	}
}
