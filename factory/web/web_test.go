package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/e2e/govern/op"
	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/gates/policy"
	"github.com/sortie-ai/sortie/factory/ports"
)

const people = `
people:
  - { id: vera@example.com, role: viewer }
  - { id: otto@example.com, role: operator }
  - { id: anna@example.com, role: approver, also: [anna-tracker] }
  - { id: paul@example.com, role: approver }
  - { id: admin@example.com, role: admin }
  - { id: rita@example.com, also: [rita-tracker] }
`

type panel struct {
	*httptest.Server
	t       *testing.T
	op      *op.Provider
	s       *server
	dir     string
	started chan string
}

func (p *panel) writePolicy(version, rest string) {
	os.WriteFile(filepath.Join(p.dir, "policy.yaml"), []byte("version: "+version+"\nlogin: { issuer: '"+p.op.URL+"', client_id: "+op.Client+" }\n"+rest), 0o600)
}

func newPanel(t *testing.T) *panel {
	t.Helper()
	p := &panel{t: t, op: op.New(), dir: t.TempDir(), started: make(chan string, 9)}
	t.Cleanup(p.op.Close)
	p.writePolicy("1", people)
	c := &config.Config{Dir: p.dir, Features: map[string]config.Feature{
		"gates": {On: true, Settings: map[string]any{"on": true, "policy": "policy.yaml"}}, "audit": {On: true}, "sandbox": {On: true}}}
	p.Server = httptest.NewUnstartedServer(nil)
	var err error
	if p.s, err = newServer(t.Context(), command.Env{Config: c, Data: p.dir}, "http://"+p.Listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	p.s.start = func(_ context.Context, actor, role string) error { p.started <- actor + " " + role; return nil }
	p.Config.Handler = p.s.handler()
	p.Start()
	t.Cleanup(p.Close)
	return p
}

// login returns a browser and the status and text of the page after the login.
func (p *panel) login(email string, claims func(map[string]any), sign func(*op.Provider, map[string]any) string) (*http.Client, int, string) {
	p.t.Helper()
	p.op.As(email, claims, sign)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	code, text := p.get(c, "/")
	return c, code, text
}

func (p *panel) get(c *http.Client, path string) (int, string) {
	p.t.Helper()
	resp, err := c.Get(p.URL + path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// own removes the one script that every page has, so that a test can refuse any other.
func own(page string) string {
	return strings.Replace(page, `<script src="/live.js" defer></script>`, "", 1)
}

func (p *panel) post(c *http.Client, path string, form url.Values, header ...string) (int, string) {
	p.t.Helper()
	req, _ := http.NewRequest("POST", p.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if header == nil {
		header = []string{"Origin", p.URL}
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
		} else {
			req.Header.Set(header[i], header[i+1])
		}
	}
	resp, err := c.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (p *panel) count(action string) int {
	recs, err := p.s.log.Records()
	if err != nil {
		p.t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

func TestLogin(t *testing.T) {
	p := newPanel(t)
	set := func(k string, v any) func(map[string]any) { return func(c map[string]any) { c[k] = v } }
	for name, c := range map[string]struct {
		email  string
		claims func(map[string]any)
		sign   func(*op.Provider, map[string]any) string
		want   int
	}{
		"good (control)":          {"vera@example.com", nil, nil, 200},
		"other case of address":   {"Vera@Example.com", nil, nil, 200},
		"wrong issuer":            {"vera@example.com", set("iss", "https://evil.example.com"), nil, 403},
		"wrong audience":          {"vera@example.com", set("aud", "another-program"), nil, 403},
		"two audiences, no party": {"vera@example.com", set("aud", []string{op.Client, "x"}), nil, 403},
		"other party":             {"vera@example.com", set("azp", "x"), nil, 403},
		"expired":                 {"vera@example.com", set("exp", 1000), nil, 403},
		"no expiry":               {"vera@example.com", func(c map[string]any) { delete(c, "exp") }, nil, 403},
		"nonce of another login":  {"vera@example.com", set("nonce", "x"), nil, 403},
		"no nonce":                {"vera@example.com", func(c map[string]any) { delete(c, "nonce") }, nil, 403},
		"address not verified":    {"vera@example.com", set("email_verified", false), nil, 403},
		"unsigned":                {"vera@example.com", nil, op.Unsigned, 403},
		"signed by another key":   {"vera@example.com", nil, op.WrongKey, 403},
		"public key as secret":    {"vera@example.com", nil, op.HS256, 403},
		"changed after signing":   {"vera@example.com", nil, op.Changed, 403},
		"no token":                {"vera@example.com", nil, func(*op.Provider, map[string]any) string { return "" }, 403},
		"unknown person":          {"eve@example.com", nil, nil, 403},
		"person without a role":   {"rita@example.com", nil, nil, 403},
		"tracker name as login":   {"anna-tracker", nil, nil, 403},
		"look-alike letter":       {"vera@example.com\u212a", nil, nil, 403},
	} {
		b, code, text := p.login(c.email, c.claims, c.sign)
		if code != c.want {
			t.Errorf("%s: %d %s", name, code, text)
		}
		p.op.As("", nil, nil)
		noFollow := &http.Client{Jar: b.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if code, _ := p.get(noFollow, "/cost"); (code == 200) != (c.want == 200) {
			t.Errorf("%s: a page answers %d afterwards", name, code)
		}
	}
	// Visitors who start logins and never finish them lock nobody out, and nobody can write a login.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for range 1001 {
		if code, _ := p.get(noFollow, "/login"); code != 303 {
			t.Fatal("login refused:", code)
		}
	}
	l := login{State: "y", Expires: time.Now().Add(time.Hour).Unix()}
	sealed := p.s.seal(l)
	if _, ok := p.s.unseal(sealed); !ok {
		t.Error("control: own login refused")
	}
	l.Expires = 1
	for _, bad := range []string{"", "x", (&server{key: []byte("other")}).seal(login{State: "y", Expires: 1 << 40}), sealed[:len(sealed)-4], p.s.seal(l)} {
		if _, ok := p.s.unseal(bad); ok {
			t.Error("accepted", bad)
		}
	}
	// A callback that was not started in this browser is a forged login.
	if code, _ := p.get(http.DefaultClient, "/callback?code=x&state=y"); code != 403 {
		t.Error("forged callback:", code)
	}
}

func TestRolesAndForms(t *testing.T) {
	p := newPanel(t)
	viewer, _, page := p.login("vera@example.com", nil, nil)
	if strings.Contains(page, `action="/start"`) {
		t.Error("a viewer sees the start button")
	}
	approver, _, _ := p.login("anna@example.com", nil, nil)
	operator, _, page := p.login("otto@example.com", nil, nil)
	if !strings.Contains(page, `action="/start"`) {
		t.Error("an operator sees no start button")
	}
	foreign := []string{"Origin", "https://evil.example.com"}
	for name, c := range map[string]struct {
		who    *http.Client
		header []string
		want   int
	}{
		"nobody":              {http.DefaultClient, nil, 401},
		"viewer":              {viewer, nil, 403},
		"approver":            {approver, nil, 403},
		"foreign origin":      {operator, foreign, 403},
		"foreign fetch site":  {operator, []string{"Sec-Fetch-Site", "cross-site"}, 403},
		"sister site":         {operator, []string{"Sec-Fetch-Site", "same-site"}, 403},
		"no origin at all":    {operator, []string{"X", "y"}, 403},
		"opaque origin":       {operator, []string{"Origin", "null"}, 403},
		"foreign name for us": {operator, []string{"Host", "evil.example.com", "Origin", "http://evil.example.com"}, 421},
	} {
		if code, text := p.post(c.who, "/start", nil, c.header...); code != c.want {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
	if len(p.started) != 0 {
		t.Fatal("a refused request started a run")
	}
	if code, _ := p.get(operator, "/start"); code != 405 {
		t.Error("GET /start:", code)
	}
	// Control: the same form from the panel itself works.
	if code, text := p.post(operator, "/start", nil); code != 200 {
		t.Error(code, text)
	}
	if who := <-p.started; who != "otto@example.com operator" {
		t.Error(who)
	}
}

func (p *panel) want(requester, scope string) policy.Wanted {
	w := policy.Wanted{Job: "T-" + requester, Requester: requester, Plan: contract.Plan{Scope: scope, RiskClass: "identity_access",
		Changes: []contract.Change{{Repo: "team/app", Files: []string{"iam.tf"}}}}}
	p.s.log.Append("x", "gate.start", w.Job, ports.Decision{Allow: true}) // every job begins with it
	if _, err := p.s.log.Append("x", "approval.wanted", w.Job, w.Detail()); err != nil {
		p.t.Fatal(err)
	}
	return w
}

func TestApprovals(t *testing.T) {
	p := newPanel(t)
	mine := p.want("anna-tracker", "<script>alert(1)</script>\u202e")
	unknown := p.want("somebody", "x")
	anna, _, _ := p.login("anna@example.com", nil, nil)
	paul, _, _ := p.login("paul@example.com", nil, nil)
	otto, _, _ := p.login("otto@example.com", nil, nil)
	form := func(w policy.Wanted) url.Values { return url.Values{"hash": {w.Hash()}, "answer": {"approve"}} }

	_, page := p.get(paul, "/approvals")
	page = own(page)
	if strings.Contains(page, "<script") || strings.Contains(page, "\u202e") || !strings.Contains(page, "&lt;script&gt;alert(1)") {
		t.Error("hostile text is not neutral:", page)
	}
	for name, c := range map[string]struct {
		who  *http.Client
		form url.Values
		want int
	}{
		"own job, tracker name":    {anna, form(mine), 403},
		"operator":                 {otto, form(mine), 403},
		"requester nobody knows":   {paul, form(unknown), 403},
		"a plan that is not asked": {paul, url.Values{"hash": {strings.Repeat("0", 64)}, "answer": {"approve"}}, 409},
		"no answer":                {paul, url.Values{"hash": {mine.Hash()}}, 400},
	} {
		if code, text := p.post(c.who, "/approvals", c.form); code != c.want {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
	if n := p.count("approval.answer"); n != 0 {
		t.Fatal("refused answers were recorded:", n)
	}
	// Control: another approver may, and only once.
	if code, text := p.post(paul, "/approvals", form(mine)); code != 200 || !strings.Contains(text, "Approved by paul@example.com. The next run goes on with it.") {
		t.Error(code, text)
	}
	if code, _ := p.post(paul, "/approvals", form(mine)); code != 409 || p.count("approval.answer") != 1 {
		t.Error("answered twice:", code)
	}
}

func TestPolicyChangeWorksAtOnce(t *testing.T) {
	p := newPanel(t)
	otto, _, _ := p.login("otto@example.com", nil, nil)
	p.writePolicy("2", strings.Replace(people, "role: operator", "role: viewer", 1))
	if code, _ := p.post(otto, "/start", nil); code != 403 {
		t.Error("a former operator started a run:", code)
	}
	p.writePolicy("2", people) // changed without a new version
	if code, _ := p.get(otto, "/"); code != 500 {
		t.Error("a policy that changed in secret was used:", code)
	}
	p.writePolicy("3", people)
	if code, _ := p.post(otto, "/start", nil); code != 200 {
		t.Error("control:", code)
	}
}

func TestPages(t *testing.T) {
	p := newPanel(t)
	add := func(action, job string, d any) {
		if _, err := p.s.log.Append("x", action, job, d); err != nil {
			t.Fatal(err)
		}
	}
	hostile := `T-1"><img src=x onerror=alert(1)>&key=T-2`
	add("gate.start", hostile, nil)
	add("usage", hostile, audit.Spend{Role: "writer", Model: "m", Usage: contract.Usage{USD: 1.25, Measured: true}})
	add("job.opened", hostile, map[string]any{"result": map[string]any{"requests": []string{"javascript:alert(1)", "https://git.example.com/1"}, "reason": "<b>x</b>"}})
	c, _, queue := p.login("vera@example.com", nil, nil)
	_, job := p.get(c, "/job?key="+url.QueryEscape(hostile))
	_, cost := p.get(c, "/cost")
	_, approvals := p.get(c, "/approvals")
	_, trust := p.get(c, "/autonomy")
	_, setup := p.get(c, "/setup")
	_, log := p.get(c, "/log")
	_, filtered := p.get(c, "/log?action=usage&job="+url.QueryEscape(hostile))
	_, search := p.get(c, "/?q="+url.QueryEscape(`"><img src=x onerror=alert(1)>`))
	for name, page := range map[string]string{"queue": queue, "job": job, "cost": cost, "approvals": approvals, "autonomy": trust, "setup": setup, "log": log, "filtered log": filtered, "search": search} {
		page = own(page)
		if strings.Contains(page, "<img") || strings.Contains(page, "<b>x") || strings.Contains(page, `href="javascript:`) {
			t.Errorf("%s: hostile text became active: %s", name, page)
		}
		// Keyboard: only native controls, no positive tabindex, no script, a link past the menu.
		if regexp.MustCompile(`(?i)<script|\son\w+\s*=\s*"|tabindex="[1-9]`).MatchString(page) || !strings.Contains(page, `class="skip" href="#main"`) || !strings.Contains(page, `lang="en"`) {
			t.Errorf("%s is not usable with a keyboard: %s", name, page)
		}
		if strings.Contains(page, "UNSAFE") {
			t.Errorf("%s: warning without a reason", name)
		}
	}
	// The link of the queue leads to the job with exactly this key.
	link := regexp.MustCompile(`href="(/job\?key=[^"]*)"`).FindStringSubmatch(queue)
	if link == nil {
		t.Fatal(queue)
	}
	if code, page := p.get(c, strings.ReplaceAll(link[1], "&amp;", "&")); code != 200 || !strings.Contains(page, "1.25") {
		t.Error(code, page)
	}
	if !strings.Contains(cost, "1.25") {
		t.Error(cost)
	}
	p.s.env.Config.Features["sandbox"] = config.Feature{}
	for _, path := range []string{"/", "/cost", "/approvals", "/autonomy", "/log", "/setup", link[1]} {
		if _, page := p.get(c, path); !strings.Contains(page, "UNSAFE MODE. Switched off: sandbox.") {
			t.Errorf("%s hides that the sandbox is off", path)
		}
	}
}

func TestListen(t *testing.T) {
	for _, args := range [][]string{{"--listen", "0.0.0.0:0"}, {"--listen", ":0"}, {"--listen", "0.0.0.0:0", "--url", "http://factory.example.com"}} {
		if err := run(t.Context(), command.Env{Config: &config.Config{}, Data: t.TempDir()}, args); err == nil || !strings.Contains(err.Error(), "--url must be the https address") {
			t.Error(args, err)
		}
	}
}
