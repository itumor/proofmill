package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/govern/op"
	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
)

// Only the classes in plan_approval wait. A page that promises more makes people feel safe.
func TestApprovalsPageNamesWhatWaits(t *testing.T) {
	p := newPanel(t)
	p.writePolicy("2", people+"plan_approval: []\n")
	c, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "no plan waits for a person") {
		t.Error("nothing waits, and the page does not say so:", page)
	}
	p.writePolicy("3", people+"plan_approval: [dependency, secrets]\n")
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "dependency, secrets") || strings.Contains(page, "network") {
		t.Error("the page does not name the classes of the policy:", page)
	}
	p.writePolicy("4", people+"plan_approval: [all]\n")
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "Every plan") {
		t.Error("every plan waits, and the page does not say so:", page)
	}
}

func TestCostNamesWhatItCounts(t *testing.T) {
	p := newPanel(t)
	p.s.log.Append("x", "gate.start", "J-1", ports.Decision{Allow: true})
	p.s.log.Append("x", "usage", "J-1", audit.Spend{Role: "rest", Usage: contract.Usage{USD: .5, Measured: true}})
	c, _, _ := p.login("vera@example.com", nil, nil)
	for _, path := range []string{"/cost", "/job?key=J-1"} {
		if _, page := p.get(c, path); strings.Contains(page, "rest,") || !strings.Contains(page, "model not named") {
			t.Errorf("%s: a use without a model reads like a broken name", path)
		}
	}
	recs, _ := p.s.log.Records()
	if _, page := p.get(c, "/cost"); !strings.Contains(page, "The tables count everything since "+recs[0].At[:10]) {
		t.Error("the page does not say for which time the tables are")
	}
}

// After an approval that does not count any more the job waits again, although no job record follows.
func TestAskedAgain(t *testing.T) {
	list := []audit.Record{{Action: "gate.start", Job: "J"}, {Action: "approval.wanted", Job: "J"},
		{Action: "approval.answer", Job: "J", Detail: json.RawMessage(`{"approve":true,"by":"anna"}`)}}
	if j := rows(list)[0]; j.State != "approved" {
		t.Fatal("control:", j.State)
	}
	if j := rows(append(list, audit.Record{Action: "approval.wanted", Job: "J"}))[0]; j.State != "waiting" || j.Reason == "" || j.Where() != "Approval" {
		t.Errorf("%s at %s: %q", j.State, j.Where(), j.Reason)
	}
}

// On a phone the chart must start at today, and every page must be in sight in the menu.
func TestPhoneStyles(t *testing.T) {
	css, _ := os.ReadFile("style.css")
	wide, phone, _ := strings.Cut(string(css), "@media (max-width: 48rem)")
	if strings.Contains(phone, "nowrap; order: 3; overflow-x: auto") || !strings.Contains(phone, ".scroll { direction: rtl;") {
		t.Error("the menu or the chart hides its end on a phone")
	}
	if strings.Contains(wide, "direction: rtl") {
		t.Error("a wide screen has the chart at the wrong side")
	}
	_, box, _ := strings.Cut(string(css), "\n.wrong {")
	if box, _, _ = strings.Cut(box, "}"); !strings.Contains(box, "overflow-wrap: anywhere") {
		t.Error("a long address in a warning makes the page wider than the phone")
	}
	if page, _ := os.ReadFile("page.html"); !strings.Contains(string(css), "\n.names td:nth-child(3) { overflow-wrap: anywhere; }") || !strings.Contains(string(page), `<table class="names"><thead><tr><th scope="col">Name</th><th scope="col">Server</th>`) {
		t.Error("the name of a variable pushes the link that changes a connection out of the phone")
	}
}

// A class nobody could name never merges alone, so the page must not count it towards that.
func TestUnclassifiedNeverMergesAlone(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	r := config.Route{Autonomy: "auto"}
	r.To.Repos = []string{"team/app"}
	c.Routes = []config.Route{r}
	p.s.log.Append("x", "autonomy.opened", "J-1", autonomy.Opened{Key: autonomy.Key{Route: autonomy.RouteID(c, r), Class: "unclassified"}, Level: "propose", Repo: "team/app", ID: "1", Head: "h", Green: true})
	p.s.log.Append("x", "job.opened", "J-1", nil)
	vera, _, _ := p.login("vera@example.com", nil, nil)
	_, page := p.get(vera, "/autonomy")
	for _, want := range []string{"<td>never, a person merges</td>", "<td>unclassified</td>\n<td>always leaves it to a person</td>"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
}

// The page must not promise a person who looks at each merge when the factory merges at once.
func TestThePageSaysWhoMergesAtOnce(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	r := config.Route{Name: "Shop", AutoMode: true}
	r.To.Connection, r.To.Repos = "forge", []string{"team/app"}
	c.Routes = []config.Route{r}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	merge := func() string {
		_, page := p.get(vera, "/autonomy")
		row := regexp.MustCompile(`(?s)<tr><th scope="row">code</th>.*?</tr>`).FindString(page)
		return row[strings.LastIndex(row, "<td>"):]
	}
	if got := merge(); !strings.Contains(got, "<b>yes</b>, as soon as everything passes") {
		t.Errorf("a project in auto mode: %s", got)
	}
	recs, err := p.s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	record := func(action, job string, detail any) error {
		_, err := p.s.log.Append("x", action, job, detail)
		return err
	}
	if err := autonomy.TurnOff(c, recs, record, "J-1", "broken team/app", r, "the release is degraded"); err != nil {
		t.Fatal(err)
	}
	if got := merge(); !strings.Contains(got, "not now, because of J-1: the release is degraded") {
		t.Errorf("after a merge that went wrong: %s", got)
	}
	c.Routes[0].AutoMode = false
	if got := merge(); !strings.Contains(got, "no, a person merges") {
		t.Errorf("control, a project whose requests a person merges: %s", got)
	}
}

func TestARevertedJobIsNotReportedTwice(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	key := autonomy.Key{Route: autonomy.RouteID(c, config.Route{}), Class: "code"}
	p.s.log.Append("x", "autonomy.opened", "J-1", autonomy.Opened{Key: key, Level: "auto", Repo: "team/app", ID: "1", Head: "h", Green: true})
	p.s.log.Append("x", "job.opened", "J-1", nil)
	p.s.log.Append("x", "autonomy.outcome", "J-1", map[string]any{"route": key.Route, "repo": "team/app", "id": "1", "head": "h", "merged": true})
	otto, _, _ := p.login("otto@example.com", nil, nil)
	if _, page := p.get(otto, "/job?key=J-1"); !strings.Contains(page, "Report as reverted") {
		t.Fatal("control: a merged job has no button to report a revert")
	}
	p.post(otto, "/reverted", url.Values{"job": {"J-1"}})
	if _, page := p.get(otto, "/job?key=J-1"); strings.Contains(page, "Report as reverted") {
		t.Error("the page asks again for a revert that is reported")
	}
}

// Nobody can take back what is not merged, and a request that nobody asked about yet may be merged.
func TestAnOpenRequestIsNotReportedAsReverted(t *testing.T) {
	p := newPanel(t)
	key := autonomy.Key{Route: autonomy.RouteID(p.s.env.Config, config.Route{}), Class: "code"}
	const at = "https://github.com/team/app/pull/1"
	p.s.log.Append("x", "autonomy.opened", "J-1", autonomy.Opened{Key: key, Level: "auto", Repo: "team/app", ID: "1", Head: "h", Green: true})
	p.s.log.Append("x", "job.opened", "J-1", map[string]any{"result": map[string]any{"state": "opened", "requests": []string{at}}})
	otto, _, _ := p.login("otto@example.com", nil, nil)
	for _, c := range []struct {
		state string
		shown bool
	}{{"", true}, {"open", false}, {"closed", false}, {"merged", true}} {
		if c.state != "" {
			p.s.log.Append("x", "request.state", "J-1", afterwards.Followed{Repo: "team/app", URL: at, State: c.state})
		}
		if _, page := p.get(otto, "/job?key=J-1"); strings.Contains(page, "Report as reverted") != c.shown {
			t.Errorf("state %q: the button is shown %v", c.state, !c.shown)
		}
	}
}

// A browser sends the host in small letters and without the usual port, however --url is written.
func TestURLAsABrowserSendsIt(t *testing.T) {
	p := newPanel(t)
	for public, host := range map[string]string{
		"https://factory.example.com": "factory.example.com", "https://Factory.Example.com/": "factory.example.com",
		"https://factory.example.com:443": "factory.example.com", "http://127.0.0.1:80": "127.0.0.1",
		"https://factory.example.com:8443": "factory.example.com:8443", "http://[::1]:80": "[::1]"} {
		s, err := newServer(t.Context(), p.s.env, public, false)
		if err != nil {
			t.Errorf("%s: %v", public, err)
			continue
		}
		for h, want := range map[string]int{host: http.StatusSeeOther, "evil.example.com": http.StatusMisdirectedRequest} {
			r, w := httptest.NewRequest("GET", "/", nil), httptest.NewRecorder()
			r.Host = h
			if s.handler().ServeHTTP(w, r); w.Code != want {
				t.Errorf("--url %s, host %s: %d", public, h, w.Code)
			}
		}
	}
	for _, public := range []string{"https://factory.example.com/panel", "https://factory.example.com?a=b", "https://ada@factory.example.com", "factory.example.com"} {
		if _, err := newServer(t.Context(), p.s.env, public, false); err == nil {
			t.Errorf("--url %s is accepted, although the panel answers at the root of a host only", public)
		}
	}
}

func TestPanelRefusesExtraArguments(t *testing.T) {
	err := run(t.Context(), command.Env{Config: &config.Config{}, Data: t.TempDir()}, []string{"--listen", "127.0.0.1:0", "8471"})
	if err == nil || !strings.Contains(err.Error(), "8471") {
		t.Error(err)
	}
}

// A person who is refused or logged out must find the way on, and a removed one the way out.
func TestNoPageIsADeadEnd(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	for path, form := range map[string]url.Values{"/start": {}, "/reverted": {"job": {"J-1"}}, "/logout": {}} {
		if _, page := p.post(c, path, form); !strings.Contains(page, `<a href="/">`) || !strings.Contains(page, "style.css") {
			t.Errorf("%s leads nowhere: %s", path, page)
		}
	}
	c, _, _ = p.login("vera@example.com", nil, nil)
	if _, page := p.get(c, "/job?key=J-9"); !strings.Contains(page, `<a href="/">`) {
		t.Error("an unknown job leads nowhere:", page)
	}
	p.writePolicy("2", "people: []\n")
	if status, page := p.get(c, "/"); status != http.StatusForbidden || !strings.Contains(page, `action="/logout"`) {
		t.Errorf("a removed person cannot change the account: %d %s", status, page)
	}
}

func TestSessionEnds(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("otto@example.com", nil, nil)
	age := func(left time.Duration) {
		p.s.mu.Lock()
		defer p.s.mu.Unlock()
		for k, v := range p.s.sessions {
			v.expires = time.Now().Add(left)
			p.s.sessions[k] = v
		}
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	age(time.Minute)
	if status, _ := p.get(c, "/"); status != http.StatusOK {
		t.Fatal("control: a session with a minute left:", status)
	}
	age(-time.Second)
	if status, _ := p.get(c, "/"); status != http.StatusSeeOther {
		t.Error("an old session still reads:", status)
	}
	if status, _ := p.post(c, "/start", url.Values{}); status != http.StatusUnauthorized || len(p.started) > 0 {
		t.Error("an old session still starts jobs:", status)
	}
}

// Another claim gives the same text another meaning, so a login from before must not go on.
func TestAnotherClaimEndsTheSession(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p.writePolicy("2", people)
	if status, _ := p.get(c, "/"); status != http.StatusOK {
		t.Fatal("control: the same login in a new version:", status)
	}
	os.WriteFile(filepath.Join(p.dir, "policy.yaml"), []byte("version: 3\nlogin: { issuer: '"+p.op.URL+"', client_id: "+op.Client+", claim: sub }\n"+people), 0o600)
	if status, _ := p.get(c, "/"); status != http.StatusSeeOther {
		t.Error("a login by mail address goes on after the claim became sub:", status)
	}
}

// The page shows the start of a long ticket and sends the reader to the rest, so it needs the way there.
func TestApprovalsLeadToTheTicket(t *testing.T) {
	p := newPanel(t)
	for i, link := range []string{"https://git.example.com/a/issues/1", "javascript:alert(1)"} {
		w := policy.Want(contract.Ticket{Key: fmt.Sprint("J-", i), Title: "x", Author: "rita-tracker", URL: link}, contract.Plan{RiskClass: "code"})
		p.s.log.Append("x", "gate.start", w.Job, ports.Decision{Allow: true})
		p.s.log.Append("x", "approval.wanted", w.Job, w.Detail())
	}
	c, _, _ := p.login("anna@example.com", nil, nil)
	_, page := p.get(c, "/approvals")
	if !strings.Contains(page, `href="https://git.example.com/a/issues/1"`) {
		t.Error("no way to the ticket")
	}
	if strings.Contains(page, `href="javascript:`) {
		t.Error("a link runs a script")
	}
}

// Two people answer in the same moment. Only one may be told that the answer counts.
func TestTwoAnswersAtOnce(t *testing.T) {
	p := newPanel(t)
	anna, _, _ := p.login("anna@example.com", nil, nil)
	paul, _, _ := p.login("paul@example.com", nil, nil)
	for i := range 5 {
		w := p.want("rita-tracker", fmt.Sprint("plan ", i))
		before := p.count("approval.answer")
		codes := make(chan int, 8)
		for n := range cap(codes) {
			c, answer := anna, "approve"
			if n%2 == 1 {
				c, answer = paul, "reject"
			}
			go func() {
				code, _ := p.post(c, "/approvals", url.Values{"hash": {w.Hash()}, "answer": {answer}})
				codes <- code
			}()
		}
		accepted := 0
		for range cap(codes) {
			if code := <-codes; code == http.StatusOK {
				accepted++
			}
		}
		if n := p.count("approval.answer") - before; accepted != 1 || n != 1 {
			t.Errorf("plan %d: %d accepted, %d recorded", i, accepted, n)
		}
	}
}
