package web

import (
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

const at = "/setup/automation"

// automated is a panel whose version has both features behind auto mode.
func automated(t *testing.T) (*panel, string) {
	t.Helper()
	old := config.Can
	config.Can = map[string]bool{"resolve_conflicts": true, "auto_now": true}
	t.Cleanup(func() { config.Can = old })
	return withFile(t)
}

// flip is the form as a browser sends it: a box that is off is missing.
func (p *panel) flip(step string, pairs ...string) url.Values {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	return with(url.Values{"n": {"0"}, "revision": {p.s.revision}, "step": {step}, "merge": {"propose"}, "close_ticket": {"on"}}, pairs...)
}

func (p *panel) route() config.Route { return p.s.config().Routes[0] }

func TestAutoModeNeedsATick(t *testing.T) {
	p, file := automated(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	before, _ := os.ReadFile(file)
	code, text := p.post(admin, at, p.flip("check", "auto_mode", "on"))
	for _, s := range []string{"Without a person:", "Always waits for a person: deleting data or infrastructure", "main branch of shop/web without a person", "may set the label factory", "Nothing keeps the factory running", `name="sure"`} {
		if code != 200 || !strings.Contains(text, s) {
			t.Errorf("%d, the review does not say %q", code, s)
		}
	}
	if code, text = p.post(admin, at, p.flip("save", "auto_mode", "on")); code != 422 || !strings.Contains(text, "Tick the box first") {
		t.Error("without the tick:", code)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) || p.count("config.changed") != 0 {
		t.Fatal("it was saved without the tick")
	}
	if code, _ = p.post(admin, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 200 || !p.route().AutoMode {
		t.Fatal("with the tick:", code)
	}
	if p.count("config.changed") != 1 {
		t.Error("no record")
	}
	if kept, _ := filepath.Glob(filepath.Join(p.dir, "settings", "*.yaml")); len(kept) != 1 {
		t.Error("no copy of the old file")
	}
	// Off needs no tick, and neither does a switch that merges nothing.
	if code, _ = p.post(admin, at, p.flip("save", "resolve_conflicts", "on", "repair_main", "on", "recover", "0")); code != 200 || !p.route().RepairMain || p.route().AutoMode || !p.route().Conflicts() || *p.route().Recover != 0 {
		t.Error("off:", code, p.route())
	}
	for _, m := range []string{"auto", "auto_now"} {
		if code, _ = p.post(admin, at, p.flip("save", "merge", m)); code != 422 {
			t.Error(m, "needs no tick:", code)
		}
	}
	if code, _ = p.post(admin, at, p.flip("save", "merge", "auto_now", "sure", "on")); code != 200 || p.route().MayMerge() != 2 {
		t.Error("merge at once:", code)
	}
}

// Every way to more merging asks for the tick, also when the number of levels does not grow.
func TestEachStepToMoreMergingNeedsATick(t *testing.T) {
	p, file := automated(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	b, _ := os.ReadFile(file)
	os.WriteFile(file, []byte(strings.Replace(string(b), "routes:\n  - ", "routes:\n  - autonomy: { default: propose, docs: auto }\n    ", 1)), 0o600)
	p.s.reload()
	if p.route().MayMerge() != 1 {
		t.Fatal("the file is not as this test needs it")
	}
	if code, _ := p.post(admin, at, p.flip("save", "merge", "auto")); code != 422 {
		t.Error("from one kind of change to all:", code)
	}
	if code, _ := p.post(admin, at, p.flip("save", "merge", "auto", "sure", "on")); code != 200 {
		t.Error("with the tick:", code)
	}
	// Now the panel keeps its own values, and the way back to the file lets the factory merge again.
	os.WriteFile(config.ChangesFile(p.dir), []byte("limits: { parallel: 2 }\n"), 0o600)
	p.s.reload()
	if code, _ := p.post(admin, at, p.flip("save", "merge", "propose")); code != 200 || p.route().MayMerge() != 0 {
		t.Fatal("less needs no tick:", code)
	}
	back := func(pairs ...string) (int, string) {
		return p.post(admin, "/setup/reset", with(url.Values{"revision": {p.s.revision}, "step": {"save"}}, pairs...))
	}
	if code, text := back(); code != 422 || !strings.Contains(text, `name="sure"`) || p.route().MayMerge() != 0 {
		t.Error("back to the file without the tick:", code)
	}
	if code, _ := back("sure", "on"); code != 200 || p.route().MayMerge() != 1 {
		t.Error("back to the file with the tick:", code)
	}
}

func TestAutomationIsForAdmins(t *testing.T) {
	p, file := automated(t)
	before, _ := os.ReadFile(file)
	for _, who := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if code, text := p.get(c, at); code != 200 || strings.Contains(text, "Review the change") || !strings.Contains(text, "<fieldset disabled>") {
			t.Error(who, "can read and not change:", code)
		}
		if code, _ := p.post(c, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 403 {
			t.Error(who, code)
		}
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("somebody without the role changed the file")
	}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if code, _ := p.get(admin, at+"?n=7"); code != 404 {
		t.Error("a project that is not there:", code)
	}
	if code, _ := p.post(admin, at, p.flip("save", "n", "7")); code != 400 {
		t.Error("a change of a project that is not there:", code)
	}
}

// After a merge that went wrong, only an admin lets the project merge at once again.
func TestMergingAgainIsForAdmins(t *testing.T) {
	p, _ := automated(t)
	c := p.s.config()
	const why, button = "the main branch <b>broke</b>", "Merge without a person again"
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if _, text := p.get(admin, at); strings.Contains(text, button) {
		t.Error("the button is there although nothing is off")
	}
	if err := autonomy.TurnOff(c, nil, func(action, job string, detail any) error {
		_, err := p.s.log.Append("run", action, job, detail)
		return err
	}, "J-1", "main", c.Routes[0], why); err != nil {
		t.Fatal(err)
	}
	off := func() bool {
		recs, err := p.s.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		return autonomy.Replay(recs, false).Locked(c, c.Routes[0]) != nil
	}
	for _, who := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if code, text := p.get(c, at); code != 200 || !strings.Contains(text, "he main branch &lt;b&gt;broke") {
			t.Error(who, "does not see why:", code)
		}
		if code, _ := p.post(c, at, p.flip("merge-again")); code != 403 || !off() {
			t.Error(who, code)
		}
	}
	if _, text := p.get(admin, at); !strings.Contains(text, button) || !strings.Contains(text, "at once now.</b> The main branch") {
		t.Error("an admin finds no button, or the reason starts with a small letter")
	}
	if code, _ := p.post(admin, at, p.flip("merge-again")); code >= 400 || off() {
		t.Error("an admin:", code)
	}
	if _, text := p.get(admin, at); strings.Contains(text, button) {
		t.Error("the button stayed")
	}
}

func TestSwitchesOfAnotherVersion(t *testing.T) {
	p, _ := automated(t)
	config.Can = map[string]bool{}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if _, text := p.get(admin, at); strings.Count(text, "ot in this version yet") != 4 {
		t.Error("the page does not say what is missing")
	}
	if code, text := p.post(admin, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 422 || !strings.Contains(text, "does not have both yet") {
		t.Error(code)
	}
}

func TestAutomationBesideAReadOnlyFile(t *testing.T) {
	p, file := automated(t)
	changes := config.ChangesFile(p.dir)
	os.WriteFile(changes, []byte("limits: { parallel: 2 }\n"), 0o600)
	p.s.reload()
	before, _ := os.ReadFile(file)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if code, _ := p.post(admin, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 200 || !p.route().AutoMode {
		t.Fatal(code)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("factory.yaml changed")
	}
	if _, text := p.get(admin, "/setup"); !strings.Contains(text, "automation of Shop") {
		t.Error("the setup page does not name the change")
	}
	if _, text := p.post(admin, "/setup/reset", url.Values{"revision": {p.s.revision}, "step": {"check"}}); !strings.Contains(text, "Shop, automation") {
		t.Error("the way back does not show what is lost")
	}
}

func TestStopButton(t *testing.T) {
	p, _ := automated(t)
	for _, who := range []string{"vera", "paul"} {
		c, _, text := p.login(who+"@example.com", nil, nil)
		if code, _ := p.post(c, "/stop", nil); code != 403 || control.Stopped(p.dir) != nil || strings.Contains(text, `action="/stop"`) {
			t.Error(who, code)
		}
	}
	otto, _, text := p.login("otto@example.com", nil, nil)
	if !strings.Contains(text, "Not running.") || !strings.Contains(text, `action="/stop"`) {
		t.Error("the start page does not say what the factory does")
	}
	if code, text := p.post(otto, "/stop", nil); code != 200 || control.Stopped(p.dir) == nil || !strings.Contains(text, "Stopped</b> by otto@example.com") {
		t.Error(code)
	}
	if p.post(otto, "/stop", url.Values{"now": {"on"}}); !control.Stopped(p.dir).Now {
		t.Error("the running jobs go on")
	}
	if p.count("factory.stopped") != 2 {
		t.Error("the log does not say who stopped it")
	}
	if code, _ := p.post(otto, "/start", nil); code != 200 || control.Stopped(p.dir) != nil || p.count("factory.started") != 1 {
		t.Error("the start does not take the stop back:", code)
	}
	if who := <-p.started; who != "otto@example.com operator" {
		t.Error(who)
	}
}

func TestTheFactoryKeepsRunning(t *testing.T) {
	p, _ := automated(t)
	k, err := control.Keep(p.dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	control.Stop(p.dir, "otto", false)
	otto, _, _ := p.login("otto@example.com", nil, nil)
	code, text := p.post(otto, "/start", nil)
	if code != 200 || !strings.Contains(text, "Keeps running</b> since") || strings.Contains(text, `action="/start"`) {
		t.Error("the page does not show it:", code)
	}
	if len(p.started) != 0 || p.s.running {
		t.Error("a second run started beside it")
	}
}

func TestWarningWithoutALimit(t *testing.T) {
	p, file := automated(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	for _, c := range []struct {
		more string
		warn bool
	}{{"", false}, {"limits: { usd_per_day: none }\n", true}} {
		os.WriteFile(file, []byte(strings.Replace(settings, "    pack: [go]\n", "    pack: [go]\n    auto_mode: true\n", 1)+c.more), 0o600)
		if _, text := p.get(admin, "/"); strings.Contains(text, "no limit for the money of a day") != c.warn {
			t.Errorf("%q: warned %v", c.more, !c.warn)
		}
	}
	for _, estimated := range []bool{false, true} {
		if _, err := p.s.log.Append("x", "usage", "A-1", map[string]any{"usage": map[string]any{"usd": 4, "measured": true, "estimated": estimated}}); err != nil {
			t.Fatal(err)
		}
		if _, text := p.get(admin, "/"); !strings.Contains(text, "US dollars used today") || strings.Contains(text, "(partly an estimate, not billed)") != estimated {
			t.Error("the money of today, with an estimate:", estimated)
		}
	}
}

func TestSummary(t *testing.T) {
	p, _ := automated(t)
	add := func(job, action string, detail any) {
		if _, err := p.s.log.Append("x", action, job, detail); err != nil {
			t.Fatal(err)
		}
	}
	for _, job := range []string{"A-1", "A-2", "A-3"} {
		add(job, "gate.start", map[string]any{"allow": true})
		add(job, "gate.merge", map[string]any{"reason": "level propose: a person merges"})
		add(job, "job.opened", map[string]any{"result": map[string]any{"requests": []string{"https://x/" + job}}})
	}
	for i, job := range []string{"A-1", "A-2"} {
		u := map[string]any{"route": "r", "class": "code", "level": "auto", "repo": "shop/web", "id": "1", "head": "abc", "green": true}
		add(job, "autonomy.opened", u)
		if i == 0 {
			add(job, "autonomy.merging", u)
		}
		u["merged"] = true
		add(job, "autonomy.outcome", u)
	}
	refused := map[string]any{"route": "r", "class": "code", "level": "auto", "repo": "shop/web", "id": "5", "head": "abc", "green": true, "merged": true}
	add("A-5", "gate.start", map[string]any{"allow": true})
	add("A-5", "job.opened", map[string]any{"result": map[string]any{"requests": []string{"https://x/A-5"}}})
	for _, action := range []string{"opened", "merging", "merge_failed", "outcome"} { // the forge refused, and a person merged
		add("A-5", "autonomy."+action, refused)
	}
	add("A-4", "job.failed", map[string]any{"result": map[string]any{"reason": "the tests never pass"}})
	recs, _ := p.s.log.Records()
	sum := summed(recs, rows(recs))
	one := func(what string, got []told, job, why string) {
		if len(got) != 1 || got[0].Job != job || got[0].Why != why {
			t.Errorf("%s: %+v", what, got)
		}
	}
	one("merged without a person", sum.Merged, "A-1", "") // a person merged A-2
	one("waits", sum.Waiting, "A-3", "level propose: a person merges")
	one("failed", sum.Failed, "A-4", "the tests never pass")
	c, _, _ := p.login("vera@example.com", nil, nil)
	if _, text := p.get(c, "/"); !strings.Contains(text, "Merged without a person <span>1</span>") {
		t.Error("the start page has no summary")
	}
}

// The page of a project of the base is there to read, and ours goes to the right place of our own file.
func TestAutomationOfAnExtendingFile(t *testing.T) {
	p, file := automated(t)
	base := filepath.Join(p.dir, "company.yaml")
	company := strings.Replace(settings, "name: Shop", "name: Company shop", 1)
	os.WriteFile(base, []byte(company), 0o600)
	os.WriteFile(file, []byte("version: 1\nextends: company.yaml\nroutes:\n  - { name: Ours, from: { connection: gh }, to: { connection: gh, repos: [our/web] } }\n"), 0o600)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if _, page := p.get(admin, at+"?n=0"); !strings.Contains(page, "comes from the base") || strings.Contains(page, "Review the change") || !strings.Contains(page, "fieldset disabled") {
		t.Error("the page of a project of the base")
	}
	if _, page := p.get(admin, at+"?n=1"); strings.Contains(page, "comes from the base") || !strings.Contains(page, "Review the change") {
		t.Error("control, the page of our project")
	}
	for _, step := range []string{"check", "save"} {
		if code, page := p.post(admin, at, p.flip(step, "n", "0", "resolve_conflicts", "on")); code != 409 || !strings.Contains(page, "comes from the base") {
			t.Error("a project of the base,", step, code)
		}
	}
	for name, x := range map[string][]string{"auto mode": {"auto_mode", "on", "sure", "on"}, "at once": {"merge", "auto_now", "sure", "on"}, "more tries": {"recover", "4"}} {
		if code, _ := p.post(admin, at, p.flip("save", append(x, "n", "1")...)); code != 422 {
			t.Errorf("%s against the company file: %d", name, code)
		}
	}
	if p.count("config.changed") != 0 {
		t.Error("a refused change is in the log")
	}
	if code, _ := p.post(admin, at, p.flip("save", "n", "1", "resolve_conflicts", "on")); code != 200 {
		t.Fatal(code)
	}
	if c := p.s.config(); c.Routes[0].ResolveConflicts || !c.Routes[1].ResolveConflicts {
		t.Errorf("%+v", c.Routes)
	}
	// Merging at once again is a record in our log and no change of the base, so an admin may do it here.
	c := p.s.config()
	if err := autonomy.TurnOff(c, nil, func(action, job string, detail any) error {
		_, err := p.s.log.Append("run", action, job, detail)
		return err
	}, "J-1", "main", c.Routes[0], "it broke"); err != nil {
		t.Fatal(err)
	}
	const button = "Merge without a person again"
	if _, page := p.get(admin, at+"?n=0"); !strings.Contains(page, button) {
		t.Error("no way back for a project of the base")
	}
	if code, _ := p.post(admin, at, p.flip("merge-again", "n", "0")); code >= 400 {
		t.Error("merging at once again:", code)
	}
	if _, page := p.get(admin, at+"?n=0"); strings.Contains(page, button) {
		t.Error("the button stayed")
	}
	if now, _ := os.ReadFile(base); string(now) != company {
		t.Error("the base changed")
	}
}

// The warning names each amount that still stops the cost, and says "nothing" only when none is left.
func TestTheMoneyWarningKnowsTheAmountOfAProject(t *testing.T) {
	const run, day, project, no = "usd_per_run", "usd_per_day", "usd_per_project_day", "Nothing in the factory stops the cost"
	inf := math.Inf(1)
	for name, c := range map[string]struct {
		limits config.Limits
		want   string
	}{
		"all are set":       {config.Limits{run: 5, day: 20, project: 5}, ""},
		"none is set":       {config.Limits{run: inf, day: inf, project: inf}, no},
		"only the project":  {config.Limits{run: inf, day: inf, project: 5}, "Only the amount of each project for a day stops the cost"},
		"no day":            {config.Limits{run: 5, day: inf, project: 5}, "Only each job and each project has its limit"},
		"no day or project": {config.Limits{run: 5, day: inf, project: inf}, "Only each job has its limit"},
		"no job":            {config.Limits{run: inf, day: 20, project: inf}, "can use up the whole amount of the day"},
	} {
		got := unlimited(&config.Config{Limits: c.limits})
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) || c.want != no && strings.Contains(got, no) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
