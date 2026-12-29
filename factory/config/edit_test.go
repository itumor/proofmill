package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const two = `# our factory
version: 1
connections:
  gh: { type: gitea, url: https://git.example.com, token: "env:PROOFMILL_GIT_TOKEN", ca_file: own.pem } # the forge
  tickets: { type: file, path: ./tickets }
routes:
  # the shop
  - from: { connection: tickets }
    to: { connection: gh, repos: [shop/web, shop/api], order: [shop/api, shop/web] }
    pack: [go]
    autonomy: { default: propose, docs: auto }
  - from: { connection: gh, path: ops/tickets, labels: [factory] } # the machines
    to: { connection: gh, repos: [ops/infra] }
models:
  writer: { harness: opencode, provider: anthropic, model: m, key: "env:PROOFMILL_MODEL_KEY" }
limits: { parallel: 2 }
`

func written(t *testing.T, text string) (file, revision string) {
	t.Helper()
	Trackers, Forges = []string{"file", "gitea", "github"}, []string{"gitea", "github"}
	t.Cleanup(func() { Trackers, Forges = []string{"file"}, []string{"gitea"} })
	file = filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	rev, err := Revision(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, rev
}

func save(t *testing.T, file string, d *Draft, err error) *Config {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "old", "1.yaml")
	before, _ := os.ReadFile(file)
	if err := d.Write(backup); err != nil {
		t.Fatal(err)
	}
	if kept, _ := os.ReadFile(backup); string(kept) != string(before) {
		t.Error("the backup is not the old file")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".factory-*")); len(left) > 0 {
		t.Error("left behind:", left)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o640 {
		t.Error("the rights of the file changed:", info.Mode())
	}
	c, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEditProject(t *testing.T) {
	shop := Project{Name: "Shop", From: "tickets", To: "gh", Repos: []string{"shop/api", "shop/web"}, Packs: []string{"go"}}

	file, rev := written(t, two)
	d, err := EditProject(file, rev, 0, &shop)
	c := save(t, file, d, err)
	r := c.Routes[0]
	if r.Name != "Shop" || !slices.Equal(r.Pack, []string{"go"}) || r.Level("docs", nil) != "auto" || len(r.To.Order) != 2 {
		t.Errorf("%+v", r)
	}
	text, _ := os.ReadFile(file)
	for _, keep := range []string{"# our factory", "# the forge", "# the shop", "# the machines", "ca_file: own.pem"} {
		if !strings.Contains(string(text), keep) {
			t.Errorf("lost %q:\n%s", keep, text)
		}
	}

	// This project may merge alone, so its right must not move to other repos, labels or checks.
	for name, change := range map[string]func(*Project){
		"repo":   func(p *Project) { p.Repos = []string{"shop/api", "shop/web", "ops/infra"} },
		"order":  func(p *Project) { p.Repos = []string{"shop/web", "shop/api"} },
		"checks": func(p *Project) { p.Packs = nil },
		"labels": func(p *Project) { p.Labels = []string{"x"} },
		"source": func(p *Project) { p.From = "gh" },
	} {
		file, rev = written(t, two)
		p := shop
		change(&p)
		if _, err := EditProject(file, rev, 0, &p); err == nil || !strings.Contains(err.Error(), "only its name") {
			t.Errorf("%s of a project that may merge alone: %v", name, err)
		}
	}

	file, rev = written(t, two)
	shop.Repos, shop.Level = []string{"shop/web", "shop/api"}, "propose"
	d, err = EditProject(file, rev, 0, &shop)
	if c := save(t, file, d, err); len(c.Routes[0].To.Order) != 0 || c.Routes[0].To.Repos[0] != "shop/web" || c.Routes[0].Level("docs", nil) != "propose" {
		t.Errorf("another order: %+v", c.Routes[0].To)
	}

	file, rev = written(t, two)
	d, err = EditProject(file, rev, -1, &Project{Name: "Docs", From: "gh", Path: "docs/tickets", Labels: []string{"factory", "a: b"}, To: "gh", Repos: []string{"docs/site"}, Level: "propose"})
	c = save(t, file, d, err)
	if len(c.Routes) != 3 || c.Tracker(c.Routes[2]).Path != "docs/tickets" || c.Routes[2].From.Labels[1] != "a: b" || c.Routes[2].Level("code", nil) != "propose" {
		t.Errorf("%+v", c.Routes)
	}
	if _, err := EditProject(file, rev, 1, nil); !errors.Is(err, ErrChanged) {
		t.Error("an old page changed a new file:", err)
	}
	rev, _ = Revision(file)
	d, err = EditProject(file, rev, 1, nil)
	if c := save(t, file, d, err); len(c.Routes) != 2 || c.Routes[1].Name != "Docs" {
		t.Errorf("%+v", c.Routes)
	}
}

func TestEditProjectRefuses(t *testing.T) {
	ok := Project{Name: "Docs", From: "gh", To: "gh", Repos: []string{"docs/site"}, Level: "propose"}
	file, rev := written(t, two)
	if _, err := EditProject(file, rev, -1, &ok); err != nil {
		t.Fatal("control:", err)
	}
	for want, change := range map[string]func(*Project){
		"needs a name":             func(p *Project) { p.Name = " " },
		"at least one repo":        func(p *Project) { p.Repos = nil },
		"plain name":               func(p *Project) { p.Repos = []string{"../x"} },
		"twice":                    func(p *Project) { p.Repos = []string{"a/b", "A/b"} },
		"level observe or propose": func(p *Project) { p.Level = "auto" },
		"not defined":              func(p *Project) { p.From = "nowhere" },
		"nobody can see":           func(p *Project) { p.Path = "a/b\nengine: x" },
		"a folder stands in":       func(p *Project) { p.From, p.Path = "tickets", "x" },
		"cannot do yet":            func(p *Project) { p.To = "tickets" },
	} {
		p := ok
		change(&p)
		if _, err := EditProject(file, rev, -1, &p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if _, err := EditProject(file, rev, 7, &ok); err == nil {
		t.Error("changed a project that does not exist")
	}
	if now, _ := Revision(file); now != rev {
		t.Error("a refused change wrote the file")
	}
	one, rev1 := written(t, good)
	if _, err := EditProject(one, rev1, 0, nil); err == nil || !strings.Contains(err.Error(), "last project") {
		t.Error("removed the last project:", err)
	}
	// Two places share one block. A change of one would change the other without a word.
	shared, rev2 := written(t, strings.NewReplacer("to: { connection: gh, repos: [ops/infra] }", "to: &x { connection: gh, repos: [ops/infra] }").Replace(two)+"  \n")
	text, _ := os.ReadFile(shared)
	os.WriteFile(shared, []byte(strings.Replace(string(text), "models:", "  - from: { connection: tickets }\n    to: *x\nmodels:", 1)), 0o600)
	rev2, _ = Revision(shared)
	if _, err := EditProject(shared, rev2, 1, &Project{Name: "x", From: "gh", To: "gh", Repos: []string{"ops/other"}, Level: "propose"}); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Error("a shared block changed twice:", err)
	}
}

func TestEditConnection(t *testing.T) {
	file, rev := written(t, two)
	d, err := EditConnection(file, rev, "gh", &Connection{Type: "gitea", URL: "https://git.example.com", Token: "env:PROOFMILL_GIT_TOKEN", Path: "ops/tickets", Statuses: map[string]string{"review": "look"}})
	c := save(t, file, d, err)
	if g := c.Connections["gh"]; g.Path != "ops/tickets" || g.Statuses["review"] != "look" || !strings.HasSuffix(g.CAFile, "own.pem") {
		t.Errorf("%+v", g)
	}
	rev, _ = Revision(file)
	d, err = EditConnection(file, rev, "hub", &Connection{Type: "github", Token: "env:PROOFMILL_GITHUB_TOKEN"})
	if c := save(t, file, d, err); c.Connections["hub"].Home() != "github.com" {
		t.Errorf("%+v", c.Connections)
	}
	rev, _ = Revision(file)
	d, err = EditConnection(file, rev, "hub", nil)
	if c := save(t, file, d, err); len(c.Connections) != 2 {
		t.Errorf("%+v", c.Connections)
	}
	rev, _ = Revision(file)
	if _, err := EditConnection(file, rev, "gh", nil); err == nil || !strings.Contains(err.Error(), "uses this connection") {
		t.Error("removed a connection in use:", err)
	}
}

// A connection says where a secret goes, so these are the ways to steal one.
func TestEditConnectionRefuses(t *testing.T) {
	file, rev := written(t, two+"features:\n  intake: { on: true }\n  after_merge: { on: true, targets: { ops/infra: [ { kind: http, ref: \"https://x.example.com\", token: \"env:PROOFMILL_WATCH\" } ] } }\n")
	if _, err := Load(file); err != nil { // the text of a feature is free, so any place will do
		file, rev = written(t, strings.Replace(two, "limits:", "features:\n  gates: { on: true, provider: \"exec:gate --key env:PROOFMILL_WATCH\" }\nlimits:", 1))
	}
	good := Connection{Type: "github", Token: "env:PROOFMILL_GITHUB_TOKEN"}
	if _, err := EditConnection(file, rev, "hub", &good); err != nil {
		t.Fatal("control:", err)
	}
	for name, x := range map[string]struct {
		conn, want string
		to         Connection
	}{
		"a variable of the machine":  {"hub", "PROOFMILL_", Connection{Type: "github", Token: "env:AWS_SECRET_ACCESS_KEY"}},
		"a file":                     {"hub", "PROOFMILL_", Connection{Type: "github", Token: "file:/etc/passwd"}},
		"a command":                  {"hub", "PROOFMILL_", Connection{Type: "github", Token: "exec:sh -c id"}},
		"the key of a model":         {"hub", "key of a model", Connection{Type: "github", Token: "env:PROOFMILL_MODEL_KEY"}},
		"a secret of a feature":      {"hub", "a feature uses", Connection{Type: "github", Token: "env:PROOFMILL_WATCH"}},
		"the token of another":       {"hub", "another server", Connection{Type: "gitea", URL: "https://evil.example.com", Token: "env:PROOFMILL_GIT_TOKEN"}},
		"no TLS":                     {"gh", "https://", Connection{Type: "gitea", URL: "http://git.example.com", Token: "env:PROOFMILL_GIT_TOKEN"}},
		"a login in the address":     {"gh", "without a login", Connection{Type: "gitea", URL: "https://a:b@git.example.com", Token: "env:PROOFMILL_GIT_TOKEN"}},
		"a folder of the machine":    {"hub", "folder", Connection{Type: "file", Path: "/etc"}},
		"a name that is a new line":  {"a\nb", "name of a connection", good},
		"a hidden sign in the place": {"hub", "nobody can see", Connection{Type: "github", Token: "env:PROOFMILL_GITHUB_TOKEN", Path: "a/\u202eb"}},
	} {
		if _, err := EditConnection(file, rev, x.conn, &x.to); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	top, r := written(t, "extends: base.yaml\n"+two)
	os.WriteFile(filepath.Join(filepath.Dir(top), "base.yaml"), []byte("version: 1\n"), 0o600)
	r, _ = Revision(top) // the base is new
	if _, err := EditConnection(top, r, "hub", &good); err == nil || !strings.Contains(err.Error(), "extends another") {
		t.Error("changed an overlay:", err)
	}
	dir := filepath.Dir(file)
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if _, err := EditConnection(file, rev, "hub", &good); err == nil || !strings.Contains(err.Error(), "cannot write") {
		t.Error("a folder that nobody may write:", err)
	}
}

// The token of the second account belongs to the server that the file names, and to nothing else.
func TestTheSecondAccountStaysWithItsServer(t *testing.T) {
	const second = "env:PROOFMILL_SECOND"
	file, rev := written(t, strings.Replace(two, "ca_file: own.pem", "ca_file: own.pem, approver: \""+second+"\"", 1))
	c, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	gh := c.Connections["gh"]
	if gh.Approver != second {
		t.Fatal("control: the file has no second account")
	}
	to := func(kind, address, token string) *Connection {
		return &Connection{Type: kind, URL: address, Token: token}
	}
	for name, x := range map[string]struct {
		conn, want string
		to         *Connection
	}{
		"another server, a new token":   {"gh", "second account", to("gitea", "https://evil.example.com", "env:PROOFMILL_NEW")},
		"another server":                {"gh", "second account", to("gitea", "https://evil.example.com", gh.Token)},
		"another port":                  {"gh", "second account", to("gitea", "https://git.example.com:8443", gh.Token)},
		"another kind":                  {"gh", "second account", to("gitlab", gh.URL, gh.Token)},
		"as the token of another":       {"hub", "second account of the connection gh", to("gitea", "https://evil.example.com", second)},
		"as a token on the same server": {"hub", "second account of the connection gh", to("gitea", gh.URL, second)},
		"as its own token":              {"gh", "second account of the connection gh", to("gitea", gh.URL, second)},
	} {
		if _, err := EditConnection(file, rev, x.conn, x.to); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := EditModels(file, rev, map[string]Model{"writer": {"opencode", "anthropic", "m", "", second}}); err == nil || !strings.Contains(err.Error(), "second account") {
		t.Error("a model server gets the token of the second account:", err)
	}
	for name, x := range map[string]*Connection{"a new token": to("gitea", gh.URL, "env:PROOFMILL_NEW"), "another spelling": to("gitea", "https://GIT.example.com:443/", gh.Token)} {
		d, err := EditConnection(file, rev, "gh", x)
		if err != nil || d.New.Connections["gh"].Approver != second {
			t.Errorf("control, %s: %v", name, err)
		}
	}
	if _, err := EditConnection(file, rev, "hub", to("gitea", "https://other.example.com", "env:PROOFMILL_NEW")); err != nil {
		t.Error("control, a token of its own:", err)
	}
	if name := c.approves("env:PROOFMILL_NEW") + c.approves(""); name != "" {
		t.Error("control:", name)
	}
}
