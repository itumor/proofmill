package web

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// nightly is a panel with a stand-in for the check whether a project is ready. It reads its settings as the
// program does, so that the log has a say.
func nightly(t *testing.T, open *[]string) (*panel, string) {
	t.Helper()
	p, file := automated(t)
	old := autonomy.OpenConditions
	autonomy.OpenConditions = func(c *config.Config, i int, _ []audit.Record, _ time.Time) []string {
		if !c.Routes[i].WantsDark() {
			t.Error("the conditions are asked for settings without the dark")
		}
		return *open
	}
	t.Cleanup(func() { autonomy.OpenConditions = old })
	plain := p.s.env.Load
	p.s.env.Load = func() (*config.Config, error) {
		c, err := plain()
		if err == nil {
			recs, _ := audit.Read(audit.File(p.dir))
			autonomy.Darken(c, recs, time.Now())
		}
		return c, err
	}
	return p, file
}

const low = "Merged tickets in 30 days: 7 of 20 <b>needed</b>."

func TestDarkIsRefusedWhileAConditionIsOpen(t *testing.T) {
	open := []string{low}
	p, file := nightly(t, &open)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	before, _ := os.ReadFile(file)
	if _, text := p.get(admin, at); !strings.Contains(text, "7 of 20 &lt;b&gt;needed") || !strings.Contains(text, `name="mode" value="dark" disabled`) {
		t.Error("the page does not show what is open")
	}
	for _, step := range []string{"check", "save"} {
		if code, text := p.post(admin, at, p.flip(step, "mode", "dark", "sure", "on")); code != 422 || !strings.Contains(text, "7 of 20") {
			t.Error(step, code)
		}
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) || p.count("dark.on") != 0 || p.count("config.changed") != 0 {
		t.Error("something was saved")
	}
}

func TestDarkFromThePage(t *testing.T) {
	var open []string
	p, file := nightly(t, &open)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	code, text := p.post(admin, at, p.flip("check", "mode", "dark"))
	for _, s := range []string{"Dark also turns on: a job waits while", "the breaker", "only an admin turns dark on again", "Without a person:", "as soon as everything passes, the factory merges", "Always waits for a person: deleting data", `name="sure"`} {
		if code != 200 || !strings.Contains(text, s) {
			t.Errorf("%d, the review does not say %q", code, s)
		}
	}
	if code, _ := p.post(admin, at, p.flip("save", "mode", "dark")); code != 422 || p.count("dark.on") != 0 {
		t.Error("without the tick:", code)
	}
	otto, _, _ := p.login("otto@example.com", nil, nil)
	if code, _ := p.post(otto, at, p.flip("save", "mode", "dark", "sure", "on")); code != 403 || p.count("dark.on") != 0 {
		t.Error("an operator:", code)
	}
	if code, _ := p.post(admin, at, p.flip("save", "mode", "dark", "sure", "on")); code != 200 || !p.route().Dark || p.route().MayMerge() != 2 {
		t.Fatal("with the tick:", code, p.route())
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "mode: dark") || !strings.Contains(string(b), "# ours") {
		t.Error(string(b))
	}
	if _, text := p.get(admin, "/setup"); !strings.Contains(text, "<span>dark</span>") {
		t.Error("the setup page does not say it")
	}

	// A number falls below its target. The page says so at once, and the button comes with the numbers.
	const button = "Turn dark on</button>"
	open = []string{low}
	if _, text := p.get(admin, "/"); !strings.Contains(text, "Shop does not run without people now.") || !strings.Contains(text, "7 of 20") {
		t.Error("the first page does not say it")
	}
	if _, text := p.get(admin, at); p.route().Dark || !strings.Contains(text, "so a person merges") || strings.Contains(text, button) {
		t.Error("the page does not say why, or offers the way back")
	}
	recs, _ := p.s.log.Records()
	if _, err := autonomy.Fall(p.s.config(), recs, func(action, job string, detail any) error {
		_, err := p.s.log.Append("run", action, job, detail)
		return err
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, _ := p.post(admin, at, p.flip("dark-again")); code != 409 || p.route().Dark {
		t.Error("turned on with an open condition:", code)
	}
	open = nil
	if _, text := p.get(admin, at); p.route().Dark || !strings.Contains(text, button) || !strings.Contains(text, "7 of 20") {
		t.Error("it came back by itself, or an admin finds no button")
	}
	if _, text := p.get(otto, at); strings.Contains(text, button) {
		t.Error("an operator finds the button")
	}
	if code, _ := p.post(otto, at, p.flip("dark-again")); code != 403 {
		t.Error("an operator:", code)
	}
	if code, _ := p.post(admin, at, p.flip("dark-again")); code >= 400 || !p.route().Dark && func() bool { p.s.reload(); return !p.route().Dark }() {
		t.Error("an admin:", code)
	}

	// Each saved change looks at the conditions, so a number that was low for a moment is not forgotten.
	open = []string{low}
	if code, _ := p.post(admin, at, p.flip("save", "mode", "dark", "recover", "2", "sure", "on")); code != 200 || p.count("dark.off") != 2 {
		t.Error("a change while a condition is open:", code, p.count("dark.off"))
	}
	open = nil
	if p.s.reload(); p.route().Dark {
		t.Error("it came back after a change")
	}

	// Off needs no tick, and the permission goes with the setting.
	if code, _ := p.post(admin, at, p.flip("save")); code != 200 || p.route().WantsDark() || p.route().MayMerge() != 0 || p.count("dark.off") != 2 {
		t.Error("off:", code, p.count("dark.off"))
	}
}

// What stands under the dark counts again when it is off, and that can be more than a person who merges.
func TestLeavingTheDarkForAutoModeNeedsATick(t *testing.T) {
	open := []string{low}
	p, file := nightly(t, &open)
	b, _ := os.ReadFile(file)
	os.WriteFile(file, []byte(strings.Replace(string(b), "routes:\n  - ", "routes:\n  - mode: dark\n    auto_mode: true\n    ", 1)), 0o600)
	p.s.reload()
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if p.route().MayMerge() != 0 {
		t.Fatal("a file that somebody edited by hand runs without people")
	}
	if _, text := p.get(admin, at); !strings.Contains(text, "No admin has turned it on yet.") || !strings.Contains(text, "7 of 20") {
		t.Error("the page does not say why")
	} else if !strings.Contains(text, "Dark is not on, so these count now, and a person merges.") {
		t.Error("the page says that the dark covers the single switches")
	}
	if code, _ := p.post(admin, at, p.flip("save", "auto_mode", "on")); code != 422 || p.route().MayMerge() != 0 {
		t.Error("from a person who merges to auto mode without the tick:", code)
	}
}
