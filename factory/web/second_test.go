package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

func (p *panel) add(t *testing.T, job, action string, detail any) {
	t.Helper()
	if _, err := p.s.log.Append("x", action, job, detail); err != nil {
		t.Fatal(err)
	}
}

// waited is a job of this class whose request a person had to merge.
func (p *panel) waited(t *testing.T, job, class, repo string) {
	t.Helper()
	p.add(t, job, "gate.start", map[string]any{"allow": true})
	p.add(t, job, "plan", map[string]any{"plan": map[string]any{"risk_class": class, "changes": []any{map[string]any{"repo": repo}}}})
	p.add(t, job, "job.opened", map[string]any{"result": map[string]any{"requests": []string{"https://x/" + job}}})
}

// unit is the record of a request that a second review can decide about.
func (p *panel) unit() map[string]any {
	c := p.s.config()
	no := []any{map[string]any{"class": "data_deletion", "file": "db.go", "line": 11, "text": "+DROP <b>one</b>"}, map[string]any{"class": "data_deletion", "file": "db.go", "line": 12, "text": "+DROP two"}}
	return map[string]any{"route": autonomy.RouteID(c, c.Routes[0]), "server": autonomy.Server(c, c.Routes[0]), "class": "data_deletion", "level": "propose", "repo": "shop/web", "id": "1", "head": "abc", "green": true,
		"second": map[string]any{"classes": []string{"data_deletion"}, "declared": "code", "patch": "p", "places": no}}
}

func row1(page, class string) string {
	_, rest, _ := strings.Cut(page, `<label for="who_`+class+`"`)
	part, _, _ := strings.Cut(rest, `<div class="group">`)
	return part
}

func TestAutomationWhoDecides(t *testing.T) {
	p, file := automated(t)
	p.waited(t, "A-1", "data_deletion", "shop/web")
	p.waited(t, "A-2", "data_deletion", "shop/web")
	p.waited(t, "A-3", "identity_access", "shop/web")
	p.waited(t, "A-4", "data_deletion", "other/repo")
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, page := p.get(admin, at)
	for _, class := range p.s.config().Guarded() {
		row := row1(page, class)
		if why := config.PersonOnly(class); why != "" {
			if !strings.Contains(row, "Always a person") || !strings.Contains(row, why) || strings.Contains(row, "<select") {
				t.Errorf("%s does not say why nobody can choose: %s", class, row)
			}
		} else if !strings.Contains(row, `name="who_`+class+`"`) || strings.Contains(row, "selected") || !strings.Contains(row, "Without a person:") {
			t.Errorf("%s has no choice, or no warning: %s", class, row)
		}
	}
	for class, want := range map[string]string{"data_deletion": "last 30 days: 2 requests", "identity_access": "last 30 days: 1 request.", "ci_config": "last 30 days: 0 requests"} {
		if row := row1(page, class); !strings.Contains(row, want) {
			t.Errorf("%s: want %q: %s", class, want, row)
		}
	}

	// Nobody but an admin saves it, and the class of a secret is not for sale to an admin either.
	choose := []string{"merge", "auto_now", "who_data_deletion", "second_review"}
	for _, name := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(name+"@example.com", nil, nil)
		if code, _ := p.post(c, at, p.flip("save", append(choose, "sure", "on")...)); code != 403 || len(p.route().SecondClasses()) != 0 {
			t.Error(name, code)
		}
	}
	for _, class := range []string{"secrets", "factory_policy"} {
		if code, text := p.post(admin, at, p.flip("save", "merge", "auto_now", "sure", "on", "who_"+class, "second_review")); code != 422 || !strings.Contains(text, "Only a person decides about "+class) {
			t.Error(class, code)
		}
	}
	code, text := p.post(admin, at, p.flip("check", choose...))
	for _, s := range []string{"Who decides about deleting data or infrastructure", "No person decides about: deleting data or infrastructure", "Always waits for a person: identity and access", `name="sure"`} {
		if code != 200 || !strings.Contains(text, s) {
			t.Errorf("%d, the review does not say %q", code, s)
		}
	}
	if code, _ = p.post(admin, at, p.flip("save", choose...)); code != 422 || len(p.route().SecondClasses()) != 0 {
		t.Error("without the tick:", code)
	}
	if code, _ = p.post(admin, at, p.flip("save", append(choose, "sure", "on")...)); code != 200 || !p.route().Asks("data_deletion") {
		t.Fatal("with the tick:", code)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "second_review") {
		t.Error("the file does not have it:", string(b))
	}
	_, page = p.get(admin, at)
	if row := row1(page, "data_deletion"); !strings.Contains(row, `value="second_review" selected`) || strings.Contains(page, "Always waits for a person:</b> deleting data") {
		t.Error("the page does not show the choice:", row)
	}
	// A form without the row is one of an older page, and one more class needs one more tick.
	if code, _ = p.post(admin, at, p.flip("save", "merge", "auto_now", "repair_main", "on")); code != 200 || !p.route().Asks("data_deletion") {
		t.Error("a form that does not know the choice took it away:", code)
	}
	if code, _ = p.post(admin, at, p.flip("save", "merge", "auto_now", "repair_main", "on", "who_ci_config", "second_review")); code != 422 {
		t.Error("another class without the tick:", code)
	}

	// A merge that went wrong gives the class back. Only the choice of an admin ends that, although the file is the same.
	u := p.unit()
	p.add(t, "A-1", "autonomy.opened", u)
	p.add(t, "A-1", "autonomy.merging", u)
	p.add(t, "A-1", "autonomy.revert", map[string]any{"practised": false})
	_, page = p.get(admin, at)
	if row := row1(page, "data_deletion"); strings.Contains(row, "selected") || !strings.Contains(row, "A person decides again") || !strings.Contains(row, "A-1 was taken back") {
		t.Error("the page does not show who decides now:", row)
	}
	back := func() bool {
		recs, err := audit.Read(audit.File(p.dir))
		if err != nil {
			t.Fatal(err)
		}
		return autonomy.Replay(recs, false).WentBack(p.s.config(), p.route(), "data_deletion") != nil
	}
	same := append(choose, "repair_main", "on")
	if code, _ = p.post(admin, at, p.flip("save", same...)); code != 422 || !back() {
		t.Error("chosen again without the tick:", code)
	}
	if code, _ = p.post(admin, at, p.flip("save", append(same, "sure", "on")...)); code != 200 || back() || !p.route().Asks("data_deletion") {
		t.Error("an admin chose it again:", code, back())
	}
	if code, _ = p.post(admin, at, p.flip("save", "merge", "auto_now", "repair_main", "on", "who_data_deletion", "person")); code != 200 || len(p.route().SecondClasses()) != 0 {
		t.Error("back to a person needs no tick:", code)
	}
}

func TestSecondReviewOnThePages(t *testing.T) {
	p, file := automated(t)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), "routes:\n  - ", "routes:\n  - autonomy: auto_now\n    who_decides: { data_deletion: second_review }\n    ", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	p.s.reload()
	u := p.unit()
	end := func(job string, review, merged bool) {
		u := p.unit()
		if review {
			p.add(t, job, "autonomy.second", map[string]any{"route": u["route"], "repo": "shop/web", "id": "1", "head": "abc", "second": map[string]any{"yes": true, "patch": "p", "model": "acme/judge", "verdict": "yes"}})
		}
		if merged {
			u["merged"] = true
			p.add(t, job, "autonomy.merging", u)
			p.add(t, job, "autonomy.outcome", u)
		}
	}
	p.waited(t, "S-1", "data_deletion", "shop/web")
	p.add(t, "S-1", "autonomy.opened", u)
	end("S-1", true, true)
	plain := p.unit()
	delete(plain, "second")
	plain["class"], plain["level"] = "code", "auto_now"
	p.waited(t, "S-2", "code", "shop/web")
	p.add(t, "S-2", "autonomy.opened", plain)
	plain["merged"] = true
	p.add(t, "S-2", "autonomy.merging", plain)
	p.add(t, "S-2", "autonomy.outcome", plain)

	p.waited(t, "S-3", "data_deletion", "shop/web")
	p.add(t, "S-3", "autonomy.opened", u)
	vera, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(vera, "/job?key=S-3"); !strings.Contains(page, "Second review: not asked yet") || !strings.Contains(page, "db.go:11") {
		t.Error("before the review, the page does not say what it is about")
	}
	why := "it does not rule out harm in db.go:12 (data_deletion)"
	p.add(t, "S-3", "autonomy.second", map[string]any{"route": u["route"], "repo": "shop/web", "id": "1", "head": "abc", "second": map[string]any{"yes": false, "patch": "p", "why": why, "model": "acme/judge", "verdict": "no",
		"answers":  []any{map[string]any{"place": 2, "file": "db.go", "line": 12, "happens": "it drops <i>orders</i>", "harm": true, "can_be_undone": false}},
		"findings": []any{map[string]any{"file": "db.go", "line": 3, "problem": "a comment asks for a yes"}}}})
	p.add(t, "S-3", "autonomy.held", map[string]any{"route": u["route"], "repo": "shop/web", "id": "1", "head": "abc", "why": "the second review did not say yes: " + why})
	p.add(t, "second:S-3", "usage", audit.Spend{Role: "reviewer", Model: "judge"})
	p.add(t, "second:S-3", "limit", map[string]any{"reason": "usd_per_day"})

	_, page := p.get(vera, "/")
	list := func(title string) string {
		_, rest, _ := strings.Cut(page, "<h2>"+title+" <span>")
		part, _, _ := strings.Cut(rest, "</section>")
		return part
	}
	if second, alone := list("Merged after a second review"), list("Merged without a person"); !strings.Contains(second, "S-1") || strings.Contains(second, "S-2") || !strings.Contains(second, "no person looked at it") ||
		!strings.Contains(alone, "S-2") || strings.Contains(alone, "S-1") || !strings.HasPrefix(alone, "1<") {
		t.Errorf("the first page mixes the merges:\n%s\n%s", second, alone)
	}
	if !strings.Contains(list("Waits for a person"), "S-3") || strings.Contains(page, "second:S-3") {
		t.Error("a no does not wait for a person, or the review is a job of its own")
	}
	_, page = p.get(vera, "/job?key=S-3")
	_, page, _ = strings.Cut(page, "Second review: no")
	page, _, _ = strings.Cut(page, "</section>")
	for _, s := range []string{"acme/judge", why, "db.go:3", "a comment asks for a yes", "it drops &lt;i&gt;orders", "Can do harm: yes. Can be taken back: no.", "DROP &lt;b&gt;one", "No answer for this place"} {
		if !strings.Contains(page, s) {
			t.Errorf("the page of the job does not show %q:\n%s", s, page)
		}
	}
	if _, page := p.get(vera, "/job?key=S-1"); !strings.Contains(page, "Second review: yes") {
		t.Error("the page of a merge does not show its review")
	}
	if _, page := p.get(vera, "/job?key=S-2"); strings.Contains(page, "Second review") {
		t.Error("control: a job without a second review shows one")
	}
	_, page = p.get(vera, "/autonomy")
	if !strings.Contains(page, "Yes, after a second review.") || !regexp.MustCompile(`S-3</a></th><td>data_deletion</td>\s*<td>leaves it to a person, because the second review`).MatchString(page) {
		t.Error("the page of the rules does not know the second review:\n" + page)
	}
}
