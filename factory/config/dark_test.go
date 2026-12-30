package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const nightly = `version: 1
connections: { gh: { type: github, token: "env:PROOFMILL_X" } }
routes:
  - name: Shop
    from: { connection: gh, labels: [factory] }
    to: { connection: gh, repos: [shop/web] }
    MODE
  - name: Other
    from: { connection: gh, labels: [other] }
    to: { connection: gh, repos: [shop/other] }
`

func nightFile(t *testing.T, mode string) string {
	t.Helper()
	old := Can
	Can = map[string]bool{"resolve_conflicts": true, "auto_now": true}
	t.Cleanup(func() { Can = old })
	file := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(file, []byte(strings.Replace(nightly, "MODE", mode, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func night(t *testing.T, mode string) *Config {
	t.Helper()
	c, err := Load(nightFile(t, mode))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The word in the file turns the protections on and lets nothing merge, whatever stands beside it.
func TestTheWordDarkAloneMergesNothing(t *testing.T) {
	for _, more := range []string{"", "\n    auto_mode: true", "\n    autonomy: auto_now", "\n    autonomy: { default: auto_now, docs: auto }"} {
		r := night(t, "mode: dark"+more).Routes[0]
		if r.MayMerge() != 0 || r.Level("code", nil) != "propose" || r.Level("docs", nil) != "propose" || r.Conflicts() || r.Alone() {
			t.Errorf("%q: %d %s", more, r.MayMerge(), r.Level("code", nil))
		}
		if !r.Holds() || !r.StopsRepeats() {
			t.Errorf("%q: the protections are off", more)
		}
		r.Dark = true
		if r.MayMerge() != 2 || r.Level("code", nil) != "auto_now" || !r.Conflicts() || !r.RepairsMain() || !r.Closes() {
			t.Errorf("%q: once it is on, something is missing", more)
		}
		if got := r.Level("secrets", []string{"secrets"}); got != "propose" {
			t.Error("a protected class in the dark:", got)
		}
	}
	if r := night(t, "mode: dark\n    autonomy: observe").Routes[0]; r.Level("code", nil) != "observe" {
		t.Error("it does more than the file says")
	}
}

func TestDarkTurnsTheProtectionsOn(t *testing.T) {
	c, plain := night(t, "mode: dark"), night(t, "")
	on := func(c *Config, i int) [4]bool {
		scenarios, _ := c.FeatureOf("tests", c.Routes[i]).Settings["scenarios"].(bool)
		coverage, _ := c.FeatureOf("plan", c.Routes[i]).Settings["coverage"].(map[string]any)
		covered, _ := coverage["on"].(bool)
		return [4]bool{scenarios, covered, c.Failover(), c.Feature("breaker").On}
	}
	if got := on(c, 0); got != [4]bool{true, true, true, true} {
		t.Error("the dark project:", got)
	}
	if got := on(c, 1); got != [4]bool{false, false, true, true} {
		t.Error("the project beside it, for which only the switches of the whole factory change:", got)
	}
	if got := on(plain, 0); got != [4]bool{} {
		t.Error("a file without the word:", got)
	}
}

func TestOnlyDarkIsAMode(t *testing.T) {
	if _, err := Load(nightFile(t, "mode: light")); err == nil {
		t.Error("any word is a mode")
	}
	c := night(t, "mode: dark\n    auto_mode: false")
	no := false
	if c.AllowAutoMode = &no; !strings.Contains(strings.Join(c.Problems(), " "), "allow_auto_mode is false") {
		t.Error("allow_auto_mode does not forbid it:", c.Problems())
	}
}

func TestEditTheMode(t *testing.T) {
	file := nightFile(t, "autonomy: auto # ours")
	rev, err := Revision(file)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Load(file)
	a := c.Routes[0].Automation()
	a.Mode = "dark"
	d, err := EditAutomation(file, rev, 0, a)
	if err != nil {
		t.Fatal(err)
	}
	if !d.New.Routes[0].WantsDark() || d.New.Routes[0].Dark || d.New.Routes[0].Autonomy != "auto" || !d.New.Routes[0].MergesMore(d.Old.Routes[0]) {
		t.Errorf("%+v", d.New.Routes[0])
	}
	a.Mode = "light"
	if _, err := EditAutomation(file, rev, 0, a); err == nil {
		t.Error("any word can be saved")
	}
}

// A run compares switches to know whether a job or a merge may go on.
func TestTheEndOfTheDarkIsAChange(t *testing.T) {
	c := night(t, "mode: dark")
	c.Routes[0].Dark = true
	n := *night(t, "mode: dark")
	if next := c.Follow(&n); next == c || next.Routes[0].Dark || next.Routes[0].MayMerge() != 0 {
		t.Error("a run goes on in the dark")
	}
	n.Routes = n.Routes[1:]
	if next := c.Follow(&n); next.Routes[0].MayMerge() != 0 || !next.Routes[0].Holds() {
		t.Error("a project that is gone from the file")
	}
}

// A company file has to allow it, as it does for auto mode.
func TestACompanyFileHasToAllowTheDark(t *testing.T) {
	own := nightFile(t, "mode: dark")
	b, err := os.ReadFile(own)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(filepath.Dir(own), "base.yaml")
	os.WriteFile(own, []byte(strings.Replace(string(b), "version: 1\nconnections: { gh: { type: github, token: \"env:PROOFMILL_X\" } }", "version: 1\nextends: base.yaml", 1)), 0o600)
	for allow, ok := range map[string]bool{"": false, "allow_auto_mode: true\n": true} {
		os.WriteFile(base, []byte("version: 1\nconnections: { gh: { type: github, token: \"env:PROOFMILL_X\" } }\nroutes: []\n"+allow), 0o600)
		if _, err := Load(own); (err == nil) != ok || !ok && !strings.Contains(err.Error(), "allow_auto_mode") {
			t.Errorf("%q: %v", allow, err)
		}
	}
}
