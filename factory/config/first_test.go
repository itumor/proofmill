package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// begin holds what somebody types on the first page. Each test changes one thing.
func begin(t *testing.T) (file string, conn Connection, p Project, m Model) {
	t.Helper()
	Trackers, Forges = []string{"file", "gitea", "github"}, []string{"gitea", "github"}
	t.Cleanup(func() { Trackers, Forges = []string{"file"}, []string{"gitea"} })
	return filepath.Join(t.TempDir(), "factory.yaml"), Connection{Type: "github", Token: "env:" + "PROOFMILL_FORGE"},
		Project{Name: "Shop: #1", Repos: []string{"shop/web"}, Labels: []string{"factory"}, Packs: []string{"go"}},
		Model{Harness: "claude-code", Provider: "anthropic", Model: "some-model", Key: "env:" + "PROOFMILL_MODEL"}
}

func TestFirst(t *testing.T) {
	file, conn, p, m := begin(t)
	p.Level = "auto" // whoever asks for more gets the level where a person merges
	d, err := First(file, "github", conn, p, m)
	if err != nil {
		t.Fatal(err)
	}
	if !Missing(file) {
		t.Fatal("the review wrote the file")
	}
	if err := d.Write("unused"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(file)
	if err != nil || len(c.Problems()) > 0 {
		t.Fatal(err, c.Problems())
	}
	if got := c.Routes[0].Project(); got.Name != p.Name || got.Level != "propose" || got.From != "github" || got.To != "github" || c.Routes[0].Level("code", nil) != "propose" {
		t.Errorf("%+v", got)
	}
	if r := c.Routes[0]; r.MayMerge() != 0 || r.AutoMode || r.ResolveConflicts {
		t.Errorf("the first project does more alone than it should: %+v", r)
	}
	if c.Models["writer"] != m || c.Models["planner"] != m || len(c.Models) != 2 || c.Connections["github"].Token != conn.Token {
		t.Errorf("%+v", c)
	}
	if b, _ := os.ReadFile(file); string(b) != d.Text() {
		t.Error("the file is not what the review showed")
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Error("others can read it:", info.Mode())
	}
	if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
		t.Error("left behind:", left)
	}
	// The file is one that the other pages can change.
	rev, _ := Revision(file)
	p.Level, p.From, p.To, p.Name = "propose", "github", "github", "Second"
	if _, err := EditProject(file, rev, -1, &p); err != nil {
		t.Error(err)
	}
}

func TestFirstRefuses(t *testing.T) {
	for name, change := range map[string]func(c *Connection, p *Project, m *Model){
		"no token":                     func(c *Connection, _ *Project, _ *Model) { c.Token = "" },
		"a variable of somebody else":  func(c *Connection, _ *Project, _ *Model) { c.Token = "env:HOME" },
		"a command as token":           func(c *Connection, _ *Project, _ *Model) { c.Token = "exec:id" },
		"a folder":                     func(c *Connection, _ *Project, _ *Model) { c.Type = "file" },
		"a forge that nobody built":    func(c *Connection, _ *Project, _ *Model) { c.Type = "gitlab" },
		"no address":                   func(c *Connection, _ *Project, _ *Model) { c.Type = "gitea" },
		"an open address":              func(c *Connection, _ *Project, _ *Model) { c.URL = "http://git.example.com" },
		"no name":                      func(_ *Connection, p *Project, _ *Model) { p.Name = " " },
		"no repo":                      func(_ *Connection, p *Project, _ *Model) { p.Repos = nil },
		"a path for a repo":            func(_ *Connection, p *Project, _ *Model) { p.Repos = []string{"../../x"} },
		"no model":                     func(_ *Connection, _ *Project, m *Model) { m.Model = "" },
		"a pair that does not work":    func(_ *Connection, _ *Project, m *Model) { m.Provider = "openai" },
		"the stub":                     func(_ *Connection, _ *Project, m *Model) { m.Harness, m.Provider = "stub", "stub" },
		"one variable for both places": func(c *Connection, _ *Project, m *Model) { m.Key = c.Token },
	} {
		file, conn, p, m := begin(t)
		change(&conn, &p, &m)
		if d, err := First(file, "x", conn, p, m); err == nil {
			t.Errorf("%s: %s", name, d.Text())
		}
		if left, _ := os.ReadDir(filepath.Dir(file)); len(left) > 0 {
			t.Error(name, "left something behind:", left)
		}
	}
}

// Whatever stands in the place of the file stays there, also when it came after the review.
func TestFirstWritesOverNothing(t *testing.T) {
	for name, put := range map[string]func(file string) error{
		"a good file":       func(f string) error { return os.WriteFile(f, []byte(two), 0o600) },
		"a mistake":         func(f string) error { return os.WriteFile(f, []byte("routes: ["), 0o600) },
		"an empty file":     func(f string) error { return os.WriteFile(f, nil, 0o600) },
		"a link to nowhere": func(f string) error { return os.Symlink("nowhere.yaml", f) },
		"a folder":          func(f string) error { return os.Mkdir(f, 0o700) },
	} {
		file, conn, p, m := begin(t)
		d, err := First(file, "github", conn, p, m)
		if err != nil {
			t.Fatal(err)
		}
		if err := put(file); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Lstat(file)
		text, _ := os.ReadFile(file)
		if Missing(file) {
			t.Error(name, "passes for a missing file")
		}
		if err := d.Write(""); !errors.Is(err, ErrChanged) {
			t.Error(name, "write:", err)
		}
		if _, err := First(file, "github", conn, p, m); !errors.Is(err, ErrChanged) {
			t.Error(name, "review:", err)
		}
		after, _ := os.Lstat(file)
		if now, _ := os.ReadFile(file); !os.SameFile(before, after) || string(now) != string(text) {
			t.Error(name, "is another one now")
		}
		if left, _ := os.ReadDir(filepath.Dir(file)); len(left) != 1 {
			t.Error(name, "left behind:", left)
		}
	}
}

func TestTwoFirstStartsAtOnce(t *testing.T) {
	file, conn, p, m := begin(t)
	const many = 20
	var drafts [many]*Draft
	for i := range drafts {
		p.Name = strings.Repeat("x", i+1)
		var err error
		if drafts[i], err = First(file, "github", conn, p, m); err != nil {
			t.Fatal(err)
		}
	}
	var errs [many]error
	var all sync.WaitGroup
	for i, d := range drafts {
		all.Go(func() { errs[i] = d.Write("") })
	}
	all.Wait()
	won := -1
	for i, err := range errs {
		if err == nil && won >= 0 {
			t.Fatal("two of them wrote the file")
		} else if err == nil {
			won = i
		} else if !errors.Is(err, ErrChanged) {
			t.Error(err)
		}
	}
	if won < 0 {
		t.Fatal("nobody wrote the file")
	}
	if b, _ := os.ReadFile(file); string(b) != drafts[won].Text() {
		t.Error("the file is not from the one that won")
	}
}

// Changes that an older factory.yaml left would win over what the person sees.
func TestFirstBesideOldChanges(t *testing.T) {
	file, conn, p, m := begin(t)
	changes := ChangesFile(t.TempDir())
	d, err := First(file, "github", conn, p, m, changes)
	if err != nil {
		t.Fatal("control:", err)
	}
	for _, old := range []string{"limits: { parallel: 9 }\n",
		"automation: { " + d.New.Folder(0) + ": { autonomy: auto } }\n", // the same project, which merged alone once
		"automation: { route-000000000000: { autonomy: auto } }\n"} {
		os.WriteFile(changes, []byte(old), 0o600)
		if _, err := First(file, "github", conn, p, m, changes); err == nil || !strings.Contains(err.Error(), "changes.yaml") {
			t.Error(old, err)
		}
	}
}
