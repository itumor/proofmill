package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBotsSetting(t *testing.T) {
	with := func(bots string) string {
		return strings.Replace(good, "repos: [a/b] }", "repos: [a/b] }\n    bots: "+bots, 1)
	}
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Routes[0].Bots) != 0 {
		t.Error("it is not off by default:", c.Routes[0].Bots)
	}
	// Finished work of an older version has a print of the route, which must stay the same.
	if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "bots") {
		t.Errorf("a route without the setting looks different: %s %v", b, err)
	}
	folder := c.Folder(0)

	c, err = load(t, with(`["renovate[bot]", "dependabot[bot]"]`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Routes[0].Bots, []string{"renovate[bot]", "dependabot[bot]"}) || len(c.Problems()) != 0 {
		t.Error(c.Routes[0].Bots, c.Problems())
	}
	if c.Folder(0) != folder {
		t.Error("the setting gives the route another folder, so its finished work is lost")
	}
	if c, err = load(t, with("[]")); err != nil || len(c.Routes[0].Bots) != 0 {
		t.Error("an empty list is not off:", err)
	}
	for name, bots := range map[string]string{"empty": `["renovate[bot]", ""]`, "blank": `[" "]`, "with a space": `["renovate[bot] "]`, "no list": `"renovate[bot]"`, "no text": `[1]`} {
		if _, err := load(t, with(bots)); err == nil {
			t.Error("accepted:", name)
		}
	}
}
