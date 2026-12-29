package web

import (
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

const settings = `version: 1
connections:
  gh: { type: github, token: "env:PROOFMILL_TEST_TOKEN" } # ours
  own: { type: gitea, url: "https://user:hunter2@git.example.com", token: "exec:vault read secret" }
routes:
  - name: Shop
    from: { connection: gh, labels: [factory] }
    to: { connection: gh, repos: [shop/web] }
    pack: [go]
features:
  gates: { on: true, policy: policy.yaml }
`

// withFile gives a panel a real settings file, as the command does.
func withFile(t *testing.T) (*panel, string) {
	t.Helper()
	trackers, forges, built := config.Trackers, config.Forges, config.Built["gates"]
	config.Trackers, config.Forges = []string{"github", "gitea", "jira"}, []string{"github", "gitea"}
	config.Built["gates"], config.Built["sandbox"] = []string{"builtin"}, []string{"docker"}
	t.Cleanup(func() { config.Trackers, config.Forges, config.Built["gates"] = trackers, forges, built })
	p := newPanel(t)
	file := filepath.Join(p.dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	p.s.env.File, p.s.env.Config = file, c
	p.s.env.Load = func() (*config.Config, error) { return config.Load(file, config.ChangesFile(p.dir)) }
	return p, file
}

var hidden = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// carry reads the hidden fields of a page, as a browser sends them.
func carry(page string) url.Values {
	out := url.Values{}
	for _, m := range hidden.FindAllStringSubmatch(page, -1) {
		out.Add(m[1], strings.NewReplacer("&#34;", `"`, "&#39;", "'", "&#43;", "+", "&amp;", "&", "&#xA;", "\n").Replace(m[2]))
	}
	return out
}

func with(v url.Values, pairs ...string) url.Values {
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return v
}

func TestAddProject(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	p, file := withFile(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/project")
	fields := with(carry(form), "name", "Docs", "from", "gh", "path", "docs/tickets", "labels", "factory, small", "query", "", "to", "gh", "repos", "docs/site\r\ndocs/theme\r\n", "level", "propose", "step", "check")
	fields["pack"] = []string{"go", "node"}
	before, _ := os.ReadFile(file)
	code, review := p.post(admin, "/setup/project", fields)
	if code != 200 || !strings.Contains(review, "docs/site, docs/theme") {
		t.Fatal(code, review)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) || p.count("config.changed") != 0 {
		t.Fatal("the review changed something")
	}
	code, setup := p.post(admin, "/setup/project", with(carry(review), "step", "save"))
	if code != 200 || !strings.Contains(setup, "Docs") || !strings.Contains(setup, "docs/tickets") {
		t.Fatal(code, setup)
	}
	c, err := config.Load(file)
	if err != nil || len(c.Routes) != 2 || len(c.Routes[1].Pack) != 2 || c.Routes[1].From.Labels[1] != "small" {
		t.Fatalf("%v %+v", err, c)
	}
	if p.count("config.changed") != 1 || p.count("panel.configure") != 1 {
		t.Error("the log does not say who changed what")
	}
	if kept, _ := filepath.Glob(filepath.Join(p.dir, "settings", "*.yaml")); len(kept) != 1 {
		t.Error("no copy of the old file:", kept)
	} else if b, _ := os.ReadFile(kept[0]); string(b) != string(before) {
		t.Error("the copy is another file")
	}
	if len(p.s.config().Routes) != 2 {
		t.Error("the panel works with the old settings")
	}
	// The same form again: the file is another one now.
	if code, text := p.post(admin, "/setup/project", with(carry(review), "step", "save")); code != 409 || !strings.Contains(text, "changed since") {
		t.Error("saved twice:", code, text)
	}
	_, form = p.get(admin, "/setup/project?n=1")
	if code, text := p.post(admin, "/setup/project", with(carry(form), "step", "remove")); code != 200 || !strings.Contains(text, "Remove Docs") {
		t.Fatal(code, text)
	} else if code, _ = p.post(admin, "/setup/project", with(carry(text), "step", "remove now")); code != 200 || len(p.s.config().Routes) != 1 {
		t.Error("not removed:", code)
	}
}

func TestSetupMistakesAndRoles(t *testing.T) {
	p, file := withFile(t)
	before, _ := os.ReadFile(file)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, form := p.get(admin, "/setup/project?n=0")
	good := func() url.Values {
		return with(carry(form), "name", `"><script>x</script>`, "from", "gh", "to", "gh", "repos", "shop/web", "level", "propose", "step", "check")
	}
	code, page := p.post(admin, "/setup/project", good())
	if code != 200 || strings.Contains(page, "<script>x") || !strings.Contains(page, "PROOFMILL_TEST_TOKEN is not set") {
		t.Error("control:", code, page)
	}
	for name, x := range map[string][]string{
		"no repo":           {"repos", ""},
		"a level too high":  {"level", "auto"},
		"unknown tracker":   {"from", "nowhere"},
		"a path for a repo": {"repos", "../../x"},
	} {
		code, page := p.post(admin, "/setup/project", with(good(), x...))
		if code != 422 || !strings.Contains(page, `role="alert"`) || strings.Contains(page, "<script>x") {
			t.Errorf("%s: %d", name, code)
		}
	}
	for _, who := range []string{"vera", "otto", "paul"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if _, setup := p.get(c, "/setup"); strings.Contains(setup, "/setup/project") || !strings.Contains(setup, "Shop") {
			t.Error(who, "sees a way to change the setup, or no project")
		}
		if code, _ := p.get(c, "/setup/project?n=0"); code != 403 {
			t.Error(who, "opens the form:", code)
		}
		for _, step := range []string{"check", "save", "remove now"} {
			if code, _ := p.post(c, "/setup/project", with(good(), "step", step)); code != 403 {
				t.Error(who, step, code)
			}
		}
	}
	if code, _ := p.post(admin, "/setup/project", with(good(), "step", "save"), "Origin", "https://evil.example.com"); code != 403 {
		t.Error("another site saved:", code)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("a refused change wrote the file")
	}
}

func TestConnectionPages(t *testing.T) {
	p, file := withFile(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, setup := p.get(admin, "/setup")
	_, own := p.get(admin, "/setup/connection?name=own")
	if strings.Contains(setup, "hunter2") || strings.Contains(setup+own, "vault") {
		t.Error("a page shows a login or a command")
	}
	_, form := p.get(admin, "/setup/connection")
	fields := func(pairs ...string) url.Values {
		return with(with(carry(form), "name", "shop-jira", "kind", "jira cloud", "url", "https://shop.example.net", "token", "PROOFMILL_JIRA", "path", "SHOP", "step", "check"), pairs...)
	}
	code, review := p.post(admin, "/setup/connection", fields())
	if code != 200 || !strings.Contains(review, "will send the token in PROOFMILL_JIRA to shop.example.net") {
		t.Fatal(code, review)
	}
	if code, _ = p.post(admin, "/setup/connection", with(carry(review), "step", "save")); code != 200 {
		t.Fatal(code)
	}
	if j := p.s.config().Connections["shop-jira"]; j.Flavor != "cloud" || j.Token != "env:PROOFMILL_JIRA" || j.Path != "SHOP" {
		t.Errorf("%+v", j)
	}
	_, form = p.get(admin, "/setup/connection")
	for name, x := range map[string][]string{
		"a secret of the machine": {"name", "b", "token", "AWS_SECRET_ACCESS_KEY"},
		"a name that is taken":    {},
		"no address for Jira":     {"name", "b", "url", ""},
	} {
		if code, _ := p.post(admin, "/setup/connection", fields(x...)); code != 422 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "# ours") || !strings.Contains(string(b), "exec:vault read secret") {
		t.Error("another connection changed:", string(b))
	}
}

func TestBrokenSettings(t *testing.T) {
	p, file := withFile(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	os.WriteFile(file, []byte("version: 1\nroutes: [ghp_secretvalue"), 0o600)
	if code, page := p.get(c, "/setup"); code != 200 || !strings.Contains(page, "has a mistake") || !strings.Contains(page, "Shop") || strings.Contains(page, "ghp_") {
		t.Error(code, page)
	}
	os.WriteFile(file, []byte(strings.Replace(settings, "Shop", "Store", 1)), 0o600)
	if _, page := p.get(c, "/setup"); strings.Contains(page, "has a mistake") || !strings.Contains(page, "Store") {
		t.Error("the corrected file does not count:", page)
	}
}

func TestLocal(t *testing.T) {
	dir := t.TempDir()
	c := &config.Config{Dir: dir, Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}, "sandbox": {On: true}}}
	srv := httptest.NewUnstartedServer(nil)
	s, err := newServer(t.Context(), command.Env{Config: c, Data: dir, Actor: "local:ada"}, "http://"+srv.Listener.Addr().String(), true)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = s.handler()
	srv.Start()
	defer srv.Close()
	p := &panel{Server: srv, t: t, s: s, dir: dir}
	browser := func() *http.Client { jar, _ := cookiejar.New(nil); return &http.Client{Jar: jar} }
	link := "/enter?word=" + s.enter
	for _, bad := range []string{"/enter", "/enter?word=", "/enter?word=x"} {
		if code, _ := p.get(browser(), bad); code != 403 {
			t.Error(bad, code)
		}
	}
	if code, page := p.get(browser(), "/"); code != 401 || strings.Contains(page, "ada") {
		t.Error("open without the link:", code)
	}
	me := browser()
	if code, page := p.get(me, link); code != 200 || !strings.Contains(page, "local:ada, admin") {
		t.Fatal(code, page)
	}
	if code, _ := p.get(browser(), link); code != 403 {
		t.Error("the link worked twice:", code)
	}
	if code, _ := p.get(browser(), "/callback?code=x&state=y"); code != 404 {
		t.Error("callback:", code)
	}
	p.post(me, "/logout", nil)
	if code, _ := p.get(me, "/"); code != 401 {
		t.Error("still in after the logout:", code)
	}
	e := command.Env{Config: c, Data: dir}
	for _, args := range [][]string{{"--local", "--listen", "0.0.0.0:0"}, {"--local", "--url", "https://x.example.com"}} {
		if err := run(t.Context(), e, args); err == nil || !strings.Contains(err.Error(), "only for this machine") {
			t.Error(args, err)
		}
	}
	other, _ := withFile(t)
	if code, _ := other.get(browser(), "/enter?word="); code != 403 {
		t.Error("a panel with a login server has a second door:", code)
	}
}

// The projects of a company file are there to read. Our own can change.
func TestProjectsOfAnExtendingFile(t *testing.T) {
	p, file := withFile(t)
	base := filepath.Join(p.dir, "company.yaml")
	company := strings.Replace(settings, "name: Shop", "name: Company shop", 1)
	os.WriteFile(base, []byte(company), 0o600)
	os.WriteFile(file, []byte("version: 1\nextends: company.yaml\nroutes:\n  - { name: Ours, from: { connection: gh }, to: { connection: gh, repos: [our/web] } } # keep\n"), 0o600)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	_, setup := p.get(admin, "/setup")
	if !strings.Contains(setup, "Company shop <small>from the base</small>") || strings.Contains(setup, `/setup/project?n=0"`) || !strings.Contains(setup, `/setup/project?n=1"`) || strings.Count(setup, "from the base") != 1 {
		t.Fatal(setup)
	}
	if !strings.Contains(setup, "connections change only in the file") || strings.Contains(setup, "/setup/connection") {
		t.Error("the page offers a change of a connection that a save refuses")
	}
	if _, page := p.get(admin, "/setup/project?n=1"); strings.Contains(page, "/setup/connection") {
		t.Error("the form of a project offers a new connection that a save refuses")
	}
	if code, page := p.get(admin, "/setup/connection"); code != 409 || !strings.Contains(page, "extends another one") {
		t.Error("the form of a connection:", code)
	}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(vera, "/setup"); !strings.Contains(page, "from the base") || strings.Contains(page, "/setup/project") {
		t.Error("a viewer:", page)
	}
	if code, page := p.get(admin, "/setup/project?n=0"); code != 409 || !strings.Contains(page, "comes from the base") {
		t.Error("the form of a project of the base:", code)
	}
	_, form := p.get(admin, "/setup/project?n=1")
	fields := func(pairs ...string) url.Values {
		return with(with(carry(form), "name", "Ours now", "from", "gh", "to", "gh", "repos", "our/web", "level", "propose", "step", "check"), pairs...)
	}
	before, _ := os.ReadFile(file)
	for _, step := range []string{"check", "save", "remove", "remove now"} {
		if code, page := p.post(admin, "/setup/project", fields("n", "0", "step", step)); code != 409 || !strings.Contains(page, "comes from the base") {
			t.Error("a project of the base,", step, code)
		}
	}
	if code, page := p.post(admin, "/setup/project", fields("repos", "shop/web")); code != 422 || !strings.Contains(page, "the base already has a route") {
		t.Error("a repo of the base:", code)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) || p.count("config.changed") != 0 {
		t.Error("a refused change wrote the file or the log")
	}
	code, review := p.post(admin, "/setup/project", fields())
	if code != 200 || !strings.Contains(review, "Ours now") || strings.Contains(review, "Company shop") {
		t.Fatal(code, review)
	}
	if code, _ = p.post(admin, "/setup/project", with(carry(review), "step", "save")); code != 200 {
		t.Fatal(code)
	}
	if c := p.s.config(); len(c.Routes) != 2 || c.Routes[0].Name != "Company shop" || c.Routes[1].Name != "Ours now" {
		t.Errorf("%+v", c.Routes)
	}
	if now, _ := os.ReadFile(base); string(now) != company {
		t.Error("the base changed")
	}
	// The panel follows the base too, and a page from before is old then.
	_, form = p.get(admin, "/setup/project?n=1")
	os.WriteFile(base, []byte(strings.Replace(company, "Company shop", "Company store", 1)), 0o600)
	if code, _ := p.post(admin, "/setup/project", fields("name", "Late")); code != 409 {
		t.Error("an old page after a change of the base:", code)
	}
	if _, setup = p.get(admin, "/setup"); !strings.Contains(setup, "Company store") {
		t.Error("the panel shows the old base")
	}
}

// A file name keeps its small letter at the start of a sentence.
func TestSentence(t *testing.T) {
	for in, want := range map[string]string{"a repo is missing": "A repo is missing.", "factory.yaml cannot weaken base.yaml": "factory.yaml cannot weaken base.yaml."} {
		if got := sentence(errors.New(in)); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
