package router

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
)

func TestStartRecordsSetup(t *testing.T) {
	// The job of a plant writes it beside the decision.
	p := &plant{}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	got := details[startRecord](t, p, "gate.start")
	if len(got) != 1 || !got[0].Allow || !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(got[0].Setup) {
		t.Fatalf("%+v", got)
	}
	for _, d := range details[map[string]any](t, p, "gate.plan") {
		if _, there := d["setup"]; there {
			t.Errorf("gate.plan has a setup: %v", d)
		}
	}

	dir := t.TempDir()
	write := func(file, text string) {
		t.Helper()
		file = filepath.Join(dir, "pack", file)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pack.yaml", "name: own\n")
	write("prompts/plan.md", "Plan small.")
	fresh := func() *Router {
		r := &Router{cfg: &config.Config{Dir: dir, Models: map[string]config.Model{"writer": {Model: "big"}}, Limits: config.Limits{"parallel": 2}}}
		r.route.Pack = []string{"./pack"}
		r.route.To.Repos = []string{"a/app"}
		return r
	}
	first := fresh().setup()
	if first == "" || first != fresh().setup() {
		t.Fatalf("the same setup has two hashes, or none: %q", first)
	}
	closes := false
	for name, change := range map[string]func(*Router){
		"the name":        func(r *Router) { r.route.Name = "Shop" },
		"the tickets":     func(r *Router) { r.route.From.Labels = []string{"other"} },
		"the repo":        func(r *Router) { r.route.To.Repos = []string{"a/other"} },
		"close_ticket":    func(r *Router) { r.route.CloseTicket = &closes },
		"transcript_days": func(r *Router) { r.cfg.Limits["transcript_days"] = 3 },
	} {
		r := fresh()
		if change(r); r.setup() != first {
			t.Errorf("%s changes the setup", name)
		}
	}
	for name, change := range map[string]func(*Router){
		"another model":     func(r *Router) { r.cfg.Models["writer"] = config.Model{Model: "small"} },
		"a further model":   func(r *Router) { r.cfg.Further = map[string][]string{"writer": {"small"}} },
		"a feature":         func(r *Router) { r.cfg.Features = map[string]config.Feature{"memory": {On: true}} },
		"a limit":           func(r *Router) { r.cfg.Limits["parallel"] = 3 },
		"a protected class": func(r *Router) { r.cfg.ExtraProtected = []string{"docs"} },
		"the autonomy":      func(r *Router) { r.route.Autonomy = "observe" },
	} {
		r := fresh()
		if change(r); r.setup() == first || r.setup() == "" {
			t.Errorf("%s does not change the setup", name)
		}
	}
	seen := map[string]bool{first: true}
	for _, file := range []string{"prompts/plan.md", "prompts/write.md", "prompts/review.md", "skills/one/SKILL.md"} {
		write(file, "Another text.")
		if s := fresh().setup(); s == "" || seen[s] {
			t.Errorf("%s does not change the setup: %q", file, s)
		} else {
			seen[s] = true
		}
	}
}

// A job that an open request held writes its start later, with the setup of that run.
func TestHeldStartRecordsSetup(t *testing.T) {
	o := newOverlapped(t, ledger.Request{Ticket: "T-7", URL: "https://forge.example/7", Files: []string{"x"}}, "x")
	o.waits(t)
	o.waits(t) // nothing new, so nothing is written
	o.cfg.Models = map[string]config.Model{"planner": {Model: "other"}}
	o.forge.other = "merged"
	o.runs(t)
	got := details[startRecord](t, o.plant, "gate.start")
	if len(got) != 2 || got[0].Setup == "" || got[1].Setup == "" || got[0].Setup == got[1].Setup {
		t.Errorf("%+v", got)
	}
}

func TestStartWithoutSetup(t *testing.T) {
	old := binary
	binary = func() string { return "" }
	defer func() { binary = old }()
	p := &plant{}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
	got := details[map[string]any](t, p, "gate.start")
	if len(got) != 1 {
		t.Fatalf("%d records", len(got))
	}
	if _, there := got[0]["setup"]; there {
		t.Errorf("%v", got[0])
	}
	if d := details[ports.Decision](t, p, "gate.start")[0]; !d.Allow {
		t.Errorf("%+v", d)
	}
}
