package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const writers = "models:\n  docs-writer: { harness: stub, provider: stub, model: stub }\n"

func TestProfiles(t *testing.T) {
	extended(t)
	c, err := load(t, good+"  model_choice: { on: true, profiles: { docs: docs-writer, web: nowhere } }\n"+writers)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Profiles(); !slices.Equal(got, []string{"docs", "web"}) {
		t.Error(got)
	}
	if p := c.Problems(); len(p) != 1 || !strings.Contains(p[0], "web") || !strings.Contains(p[0], "nowhere") {
		t.Errorf("want one problem, for the unknown role: %q", p)
	}
	for name, want := range map[string]string{"": "writer", "docs": "docs-writer", "web": "", "docs-writer": "", "writer": ""} {
		role, err := c.ProfileRole(name)
		if role != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", name, role, err)
		}
		if err != nil && (!errors.Is(err, ErrProfile) || !strings.Contains(err.Error(), name)) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestNoProfiles(t *testing.T) {
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Problems(); len(p) != 0 || len(c.Profiles()) != 0 {
		t.Error(p, c.Profiles())
	}
	if role, err := c.ProfileRole(""); role != "writer" || err != nil {
		t.Error(role, err)
	}
	if _, err := c.ProfileRole("docs"); !errors.Is(err, ErrProfile) {
		t.Error(err)
	}
	for _, bad := range []string{"{ '../x': writer }", "{ docs: { image: x } }", "{ docs: '' }"} {
		if _, err := load(t, good+"  model_choice: { on: true, profiles: "+bad+" }\n"); err == nil {
			t.Error("accepted:", bad)
		}
	}
}
