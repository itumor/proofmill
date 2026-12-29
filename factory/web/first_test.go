package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
)

// firstPanel is a panel of one person in a folder without factory.yaml, and the browser that opened its link.
func firstPanel(t *testing.T, dir string) (*panel, *http.Client, string) {
	t.Helper()
	trackers, forges, gates, sandbox := config.Trackers, config.Forges, config.Built["gates"], config.Built["sandbox"]
	config.Trackers, config.Forges = []string{"github", "gitea", "jira"}, []string{"github", "gitea"}
	config.Built["gates"], config.Built["sandbox"] = []string{"builtin"}, []string{"docker"}
	t.Cleanup(func() {
		config.Trackers, config.Forges, config.Built["gates"], config.Built["sandbox"] = trackers, forges, gates, sandbox
	})
	file, data := filepath.Join(dir, "factory.yaml"), filepath.Join(dir, "data")
	os.MkdirAll(data, 0o700)
	e := command.Env{File: file, Data: data, Actor: "local:ada", Load: func() (*config.Config, error) { return config.Load(file, config.ChangesFile(data)) }}
	if err := settle(&e, true); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	s, err := newServer(t.Context(), e, "http://"+srv.Listener.Addr().String(), true)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = s.handler()
	srv.Start()
	t.Cleanup(srv.Close)
	p := &panel{Server: srv, t: t, s: s, dir: data}
	jar, _ := cookiejar.New(nil)
	me := &http.Client{Jar: jar}
	code, page := p.get(me, "/enter?word="+s.enter)
	if code != 200 || !strings.Contains(page, `action="/setup/first"`) {
		t.Fatal("the link does not lead to the first page:", code, page)
	}
	return p, me, file
}

func firstFields(pairs ...string) url.Values {
	return with(url.Values{"pack": {"go"}}, append([]string{"kind", "github", "url", "", "token", "PROOFMILL_TEST_TOKEN", "name", "Shop", "repo", "shop/web", "labels", "factory",
		"runs", "claude-code anthropic", "model", "some-model", "key", "PROOFMILL_TEST_KEY", "model_url", "", "step", "check"}, pairs...)...)
}

func TestFirstStart(t *testing.T) {
	p, me, file := firstPanel(t, t.TempDir())
	for _, path := range []string{"/", "/setup", "/setup/project", "/setup/automation?n=0", "/results", "/log", "/cost"} {
		if code, page := p.get(me, path); code != 200 || !strings.Contains(page, `action="/setup/first"`) {
			t.Error(path, code)
		}
	}
	p.s.start = func(context.Context, string, string) error { t.Error("a run started without settings"); return nil }
	before, _ := os.ReadFile(audit.File(p.dir))
	for _, path := range []string{"/start", "/stop", "/undo", "/check", "/setup/automation"} {
		if code, page := p.post(me, path, url.Values{"n": {"0"}, "job": {"SHOP-1"}, "merge": {"auto"}, "step": {"save"}}); code != 200 || !strings.Contains(page, `action="/setup/first"`) {
			t.Error("POST", path, code)
		}
	}
	if now, _ := os.ReadFile(audit.File(p.dir)); string(now) != string(before) || control.Stopped(p.dir) != nil {
		t.Error("a button did something without settings")
	}
	_, form := p.get(me, "/setup/first")
	if !strings.Contains(form, file) || strings.Contains(form, "jira") || !strings.Contains(form, `value="factory"`) {
		t.Error("the form does not say where it writes, or offers a tracker that takes no code:", form)
	}
	code, review := p.post(me, "/setup/first", firstFields("level", "auto", "autonomy", "auto", "auto_mode", "on"))
	for _, want := range []string{"autonomy: propose", "will send the token in PROOFMILL_TEST_TOKEN to github.com", "PROOFMILL_TEST_TOKEN is not set", "PROOFMILL_TEST_KEY is not set", file} {
		if code != 200 || !strings.Contains(review, want) {
			t.Fatal(code, "the review lacks", want, review)
		}
	}
	if !config.Missing(file) || p.count("config.changed") != 0 {
		t.Fatal("the review wrote something")
	}
	if code, back := p.post(me, "/setup/first", with(carry(review), "step", "back")); code != 200 || !strings.Contains(back, `value="shop/web"`) || !strings.Contains(back, `value="PROOFMILL_TEST_KEY"`) {
		t.Error("the way back loses what was typed:", code, back)
	}
	code, setup := p.post(me, "/setup/first", with(carry(review), "step", "save"))
	if code != 200 || !strings.Contains(setup, "Shop") || !strings.Contains(setup, "/setup/project?n=0") {
		t.Fatal(code, setup)
	}
	c, err := config.Load(file)
	if err != nil || c.Routes[0].Level("code", nil) != "propose" || c.Routes[0].MayMerge() != 0 || c.Connections["github"].Token != "env:"+"PROOFMILL_TEST_TOKEN" || c.Models["writer"].Model != "some-model" {
		t.Fatalf("%v %+v", err, c)
	}
	if p.count("config.changed") != 1 || p.count("panel.configure") != 1 {
		t.Error("the log does not say who wrote the file")
	}
	if b, _ := os.ReadFile(audit.File(p.dir)); strings.Contains(string(b), `"backup"`) {
		t.Error("the log names a copy of a file that never was")
	}
	// The panel goes on as usual, and the first page is over.
	if code, page := p.get(me, "/"); code != 200 || strings.Contains(page, `action="/setup/first"`) {
		t.Error("the jobs:", code)
	}
	if code, page := p.get(me, "/setup/first"); code != 200 || !strings.Contains(page, "/setup/project?n=0") {
		t.Error("the first page again:", code)
	}
	before, _ = os.ReadFile(file)
	if code, _ := p.post(me, "/setup/first", with(carry(review), "name", "Other", "step", "save")); code != 409 {
		t.Error("saved twice:", code)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("the file was written over")
	}
}

func TestFirstStartMistakes(t *testing.T) {
	p, me, file := firstPanel(t, t.TempDir())
	const secret = "ghp_" + "looksLikeARealOne"
	for name, x := range map[string][]string{
		"a token instead of a name": {"token", secret},
		"a key instead of a name":   {"key", secret},
		"both the same variable":    {"key", "PROOFMILL_TEST_TOKEN"},
		"no label":                  {"labels", " , "},
		"no repo":                   {"repo", ""},
		"a path for a repo":         {"repo", "../../x"},
		"a tracker without code":    {"kind", "jira"},
		"a folder":                  {"kind", "file"},
		"no model":                  {"model", ""},
		"markup":                    {"name", "<script>x</script>", "model", ""},
	} {
		for _, step := range []string{"check", "save"} {
			code, page := p.post(me, "/setup/first", with(firstFields(x...), "step", step))
			if code != 422 || !strings.Contains(page, `role="alert"`) || strings.Contains(page, secret) || strings.Contains(page, "<script>x") {
				t.Errorf("%s, %s: %d", name, step, code)
			}
		}
	}
	if code, _ := p.post(me, "/setup/first", firstFields("step", "save"), "Origin", "https://evil.example.com"); code != 403 {
		t.Error("another site wrote the file:", code)
	}
	stranger := &http.Client{}
	if code, page := p.get(stranger, "/setup/first"); code != 401 || strings.Contains(page, file) {
		t.Error("open without the link:", code)
	}
	if code, _ := p.post(stranger, "/setup/first", firstFields("step", "save")); code != 401 {
		t.Error("written without the link:", code)
	}
	if b, _ := os.ReadFile(audit.File(p.dir)); !config.Missing(file) || strings.Contains(string(b), secret) {
		t.Error("a refused form wrote the file, or the log holds the secret")
	}
}

// Somebody else may put the file there while the form is open.
func TestAFileThatCameMeanwhile(t *testing.T) {
	dir := t.TempDir()
	one, ada, file := firstPanel(t, dir)
	two, eve, _ := firstPanel(t, dir)
	if code, _ := one.post(ada, "/setup/first", firstFields("step", "save")); code != 200 {
		t.Fatal(code)
	}
	before, _ := os.ReadFile(file)
	if code, page := two.post(eve, "/setup/first", firstFields("name", "Other", "step", "save")); code != 409 || !strings.Contains(page, "nothing was written") {
		t.Error("the second one:", code, page)
	}
	if now, _ := os.ReadFile(file); string(now) != string(before) {
		t.Error("the second one wrote over the first")
	}
	if code, page := two.get(eve, "/setup"); code != 200 || !strings.Contains(page, "Shop") {
		t.Error("the second panel does not use the file:", code)
	}

	p, me, file := firstPanel(t, t.TempDir())
	const broken = "version: 1\nroutes: [ghp_secretvalue"
	os.WriteFile(file, []byte(broken), 0o600)
	if code, page := p.get(me, "/"); code != 409 || !strings.Contains(page, "has a mistake") || strings.Contains(page, "ghp_") {
		t.Error("a file with a mistake passes for a missing one:", code, page)
	}
	if code, _ := p.post(me, "/setup/first", firstFields("step", "save")); code != 409 {
		t.Error("written over a mistake:", code)
	}
	if now, _ := os.ReadFile(file); string(now) != broken {
		t.Error("the file with the mistake is another one now")
	}
	os.Remove(file)
	if code, page := p.get(me, "/"); code != 200 || strings.Contains(page, "has a mistake") {
		t.Error("the form does not come back:", code)
	}
}

// While there is no file nobody said how long transcripts stay, so none may go.
func TestTheFirstStartRemovesNothing(t *testing.T) {
	p, me, _ := firstPanel(t, t.TempDir())
	old := filepath.Join(p.dir, "transcripts", "JOB-1", "writer.jsonl")
	os.MkdirAll(filepath.Dir(old), 0o700)
	os.WriteFile(old, []byte("{}\n"), 0o600)
	long := time.Now().AddDate(-1, 0, 0)
	os.Chtimes(old, long, long)
	asked := 0
	p.s.look = func(context.Context, command.Env, afterwards.Options) error { asked++; return nil }
	once, stop := context.WithCancel(t.Context())
	stop() // one round
	p.s.background(once, time.Hour)
	if _, err := os.Stat(old); err != nil || asked != 0 {
		t.Error("the panel worked without settings:", err, asked)
	}
	if code, _ := p.post(me, "/setup/first", firstFields("step", "save")); code != 200 {
		t.Fatal(code)
	}
	p.s.background(once, time.Hour)
	if _, err := os.Stat(old); err == nil || asked != 1 {
		t.Error("control: the panel does not work with the new file:", asked)
	}
}

// With a login server the file must exist, and a file that is there is never taken for a missing one.
func TestOnlyLocalStartsWithoutAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "factory.yaml")
	load := func() (*config.Config, error) { return config.Load(file) }
	if err := settle(&command.Env{File: file, Load: load}, false); !errors.Is(err, os.ErrNotExist) {
		t.Error("with a login server:", err)
	}
	e := command.Env{File: file, Load: load}
	if err := settle(&e, true); err != nil || e.Config == nil {
		t.Error("control:", err)
	}
	os.WriteFile(file, []byte("routes: ["), 0o600)
	if err := settle(&command.Env{File: file, Load: load}, true); err == nil {
		t.Error("a mistake passes for a missing file")
	}
}

// A data folder that knew a policy file belongs to a team. Without its factory.yaml nobody gets in alone.
func TestNoFirstStartBesideAPolicy(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	log.Append("panel", "policy", "", map[string]any{"policy": "x", "version": 3})
	e := command.Env{File: filepath.Join(data, "factory.yaml"), Data: data, Config: &config.Config{}}
	config.Built["gates"], e.Load = []string{"builtin"}, func() (*config.Config, error) { return nil, os.ErrNotExist }
	defer delete(config.Built, "gates")
	if _, err := newServer(t.Context(), e, "http://127.0.0.1:1", true); err == nil || !strings.Contains(err.Error(), "a policy file was in use") {
		t.Error(err)
	}
}
