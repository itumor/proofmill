package web

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/trace"
	"github.com/itumor/proofmill/internal/waittest"
)

func init() {
	ports.Describe("guest", ports.Way{Title: "With a guest", About: "Only <b>for</b> a test.", Estimated: true, Roles: []string{"writer"},
		Needs: func(ports.Env) []string { return []string{"Open the door."} }})
}

func withWays(t *testing.T) (*panel, string) {
	t.Helper()
	p, file := withModels(t)
	config.Built["model_choice"] = []string{"builtin", "guest"} // withModels puts the old ones back
	return p, file
}

func TestChangeWays(t *testing.T) {
	p, file := withWays(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, setup := p.get(admin, "/setup")
	if !strings.Contains(setup, "How models are reached") || !strings.Contains(setup, "Through the API, with a key") || !strings.Contains(setup, `href="/setup/ways"`) || strings.Contains(setup, "not billed") {
		t.Fatal(setup)
	}
	_, form := p.get(admin, "/setup/ways")
	for _, want := range []string{`value="builtin" checked`, `value="guest" required`, "With a guest", "Only &lt;b&gt;for&lt;/b&gt; a test.", "Open the door.", "not for this role", "from its next job on"} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q: %s", want, form)
		}
	}
	fields := func(pairs ...string) url.Values {
		return with(with(carry(form), "way", "builtin", "step", "check"), pairs...)
	}
	n := map[string]string{}
	for i := range 9 {
		if role := carry(form).Get(fmt.Sprintf("role%d", i)); role != "" {
			n[role] = fmt.Sprintf("way%d", i)
		}
	}
	if n["writer"] == "" || n["reviewer"] == "" {
		t.Fatal(n)
	}
	before, _ := os.ReadFile(file)
	for name, bad := range map[string]struct {
		send url.Values
		want string
	}{
		"nothing chosen":      {fields("way", ""), "choose how"},
		"unknown":             {fields("way", "nothing"), "there is no way"},
		"a program":           {fields("way", "exec:sh -c true"), "there is no way"},
		"does not fit a role": {fields(n["reviewer"], "guest"), "The reviewer cannot reach its model with"},
	} {
		if code, page := p.post(admin, "/setup/ways", bad.send); code != 422 || !strings.Contains(page, bad.want) && !strings.Contains(page, strings.ToUpper(bad.want[:1])+bad.want[1:]) || !strings.Contains(page, `role="alert"`) {
			t.Errorf("%s: %d %s", name, code, page)
		}
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Fatal("a refused change was written")
	}
	code, review := p.post(admin, "/setup/ways", fields(n["writer"], "guest"))
	if code != 200 || !strings.Contains(review, "With a guest (guest)") || !strings.Contains(review, "Open the door.") || !strings.Contains(review, "estimate, not billed") {
		t.Fatal(code, review)
	}
	if code, page := p.post(admin, "/setup/ways", with(carry(review), "step", "back")); code != 200 || !strings.Contains(page, `value="guest" selected`) {
		t.Error("back lost the choice:", code)
	}
	code, setup = p.post(admin, "/setup/ways", with(carry(review), "step", "save"))
	if code != 200 || p.s.config().Way("writer") != "guest" || p.s.config().Way("reviewer") != "builtin" {
		t.Fatal(code, p.s.config().Ways())
	}
	for _, want := range []string{"Every other role", "The writer", "The dollars are an estimate, not billed.", "Open the door."} {
		if !strings.Contains(setup, want) {
			t.Errorf("the setup page lacks %q", want)
		}
	}
	if _, page := p.get(admin, "/setup/limits"); !strings.Contains(page, "An estimate counts too, although it is not billed.") || !strings.Contains(page, "removes those that are there") {
		t.Error("the limits do not say what an estimate means")
	}
	if code, page := p.post(admin, "/setup/ways", with(carry(review), "step", "save")); code != 409 || !strings.Contains(page, "changed since") {
		t.Error("an old page wrote again:", code)
	}
	if p.count("config.changed") != 1 {
		t.Error("no record of the change")
	}
	for _, who := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if code, _ := p.get(c, "/setup/ways"); code != 403 {
			t.Error(who, code)
		}
		if code, _ := p.post(c, "/setup/ways", url.Values{"revision": {p.s.revision}, "step": {"save"}, "way": {"builtin"}}); code != 403 {
			t.Error(who, "post", code)
		}
	}
}

func TestDollarsThatNobodyBills(t *testing.T) {
	use := func(p *panel, job string, guess bool) {
		p.s.log.Append("x", "gate.start", job, ports.Decision{Allow: true})
		p.s.log.Append("x", "usage", job, audit.Spend{Role: "writer", Model: "m", Usage: contract.Usage{USD: 1.5, Measured: true, Estimated: guess}})
	}
	for name, c := range map[string]struct {
		calls []bool
		want  string
	}{"billed (control)": {[]bool{false, false}, ""}, "all": {[]bool{true, true}, "estimate, not billed"}, "some": {[]bool{false, true}, "partly an estimate, not billed"}} {
		p := newPanel(t)
		for _, guess := range c.calls {
			use(p, "J-1", guess)
		}
		vera, _, _ := p.login("vera@example.com", nil, nil)
		for _, path := range []string{"/cost", "/job?key=J-1"} {
			_, page := p.get(vera, path)
			if strings.Contains(page, "not billed") != (c.want != "") || !strings.Contains(page, c.want) || c.want == guess && strings.Contains(page, "partly") || !strings.Contains(page, "3.00") {
				t.Errorf("%s: %s: %s", name, path, page)
			}
		}
		if _, page := p.get(vera, "/cost"); strings.Contains(page, "An estimate counts too") != (c.want != "") {
			t.Error(name, "the limits on the cost page")
		}
	}
}

// What the steps say comes from a model, so the page must not take it for HTML.
func TestTheStepsOfAJob(t *testing.T) {
	p := newPanel(t)
	p.s.log.Append("x", "gate.start", "J-1", ports.Decision{Allow: true})
	vera, _, _ := p.login("vera@example.com", nil, nil)
	tag := func() string {
		resp, err := vera.Get(p.URL + "/job?key=J-1")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.Header.Get("ETag")
	}
	quiet := tag()
	if _, page := p.get(vera, "/job?key=J-1"); strings.Contains(page, `id="h-live"`) {
		t.Error("control: nobody works yet")
	}
	ctx, done := trace.Watch(t.Context(), p.dir, "J-1", 14, nil, func(string, string, any) error { return nil })
	defer done()
	w := trace.Begin(ctx, "writer")
	if tag() == quiet {
		t.Error("an open page does not learn that somebody works")
	}
	if _, page := p.get(vera, "/job?key=J-1"); !strings.Contains(page, "The writer works") || !strings.Contains(page, "No step is known") {
		t.Error(page)
	}
	w.Step(`says: <img src=x onerror="alert(1)">`)
	w.Step("reads cart.go")
	page := ""
	for deadline := time.Now().Add(waittest.HangGuard); !strings.Contains(page, "reads cart.go"); _, page = p.get(vera, "/job?key=J-1") {
		if time.Now().After(deadline) {
			t.Fatal("the step does not come:", page)
		}
	}
	if strings.Contains(page, "<img") || !strings.Contains(page, "says: &lt;img src=x") || strings.Contains(page, "No step is known") {
		t.Error(page)
	}
	// The log knows that the job ended, also when a killed run left its file behind.
	p.s.log.Append("x", "job.failed", "J-1", map[string]any{"result": map[string]any{"reason": "killed"}})
	if _, page := p.get(vera, "/job?key=J-1"); strings.Contains(page, `id="h-live"`) {
		t.Error("a job that ended still works")
	}
}

func TestHowToOpenAJob(t *testing.T) {
	p := newPanel(t)
	p.s.env.Config.Limits = map[string]float64{"transcript_days": 14}
	p.s.log.Append("x", "gate.start", "J-1", ports.Decision{Allow: true})
	vera, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(vera, "/job?key=J-1"); strings.Contains(page, "proofmill open") {
		t.Error("control: there is nothing to open")
	}
	kept := filepath.Join(p.dir, "transcripts", "J-1", "writer.jsonl")
	os.MkdirAll(filepath.Dir(kept), 0o700)
	os.WriteFile(kept, []byte("SECRET-IN-IT"), 0o600)
	_, page := p.get(vera, "/job?key=J-1")
	until := time.Now().UTC().AddDate(0, 0, 14).Format(time.DateOnly)
	if !strings.Contains(page, "proofmill open J-1 --role writer") || !strings.Contains(page, "Do not trust it") || !strings.Contains(page, until) || strings.Contains(page, p.dir) || strings.Contains(page, "SECRET") {
		t.Error(page)
	}
	p.s.local = true
	if _, page := p.get(vera, "/job?key=J-1"); !strings.Contains(page, "proofmill --data &#39;"+p.dir+"&#39; open J-1 --role writer") {
		t.Error(page)
	}
}
