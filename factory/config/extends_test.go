package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const companyFile = `version: 1
connections:
  gh: { type: gitea, url: https://git.example.com, token: "env:PROOFMILL_X" }
routes:
  - { name: Base one, from: { connection: gh }, to: { connection: gh, repos: [base/one] }, pack: [go] }
  - { name: Base two, from: { connection: gh }, to: { connection: gh, repos: [base/two] }, autonomy: auto }
`

const ownRoutes = `routes:
  # the shop
  - { name: Shop, from: { connection: gh }, to: { connection: gh, repos: [our/shop] }, autonomy: auto } # merges alone
  # the docs
  - name: Docs
    from: { connection: gh }
    to: { connection: gh, repos: [our/docs, our/site], order: [our/site, our/docs] }
`

// extending writes a file with these routes next to the company file.
func extending(t *testing.T, routes string) (file, base, revision string) {
	t.Helper()
	file, _ = written(t, "# ours\nversion: 1\nextends: company.yaml\n"+routes)
	base = filepath.Join(filepath.Dir(file), "company.yaml")
	if err := os.WriteFile(base, []byte(companyFile), 0o600); err != nil {
		t.Fatal(err)
	}
	revision, err := Revision(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, base, revision
}

func names(c *Config) string {
	var out []string
	for i, r := range c.Routes {
		if c.FromBase(i) {
			r.Name = "(" + r.Name + ")"
		}
		out = append(out, r.Name)
	}
	return strings.Join(out, ", ")
}

func TestEditProjectOfAnExtendingFile(t *testing.T) {
	added := Project{Name: "New", From: "gh", To: "gh", Repos: []string{"our/new"}, Level: "propose"}
	docs := Project{Name: "Pages", From: "gh", To: "gh", Repos: []string{"our/docs"}, Level: "observe"}
	shop := Project{Name: "Store", From: "gh", To: "gh", Repos: []string{"our/shop"}} // it may merge alone, so only the name changes
	for name, c := range map[string]struct {
		routes string
		i      int
		p      *Project
		want   string
	}{
		"change the last":       {ownRoutes, 3, &docs, "(Base one), (Base two), Shop, Pages"},
		"rename the first":      {ownRoutes, 2, &shop, "(Base one), (Base two), Store, Docs"},
		"remove the first":      {ownRoutes, 2, nil, "(Base one), (Base two), Docs"},
		"add":                   {ownRoutes, -1, &added, "(Base one), (Base two), Shop, Docs, New"},
		"add without routes":    {"", -1, &added, "(Base one), (Base two), New"},
		"add to empty routes":   {"routes:\n", -1, &added, "(Base one), (Base two), New"},
		"add to a list of none": {"routes: []\n", -1, &added, "(Base one), (Base two), New"},
		"remove the only one":   {"routes:\n  - { name: Shop, from: { connection: gh }, to: { connection: gh, repos: [our/shop] } }\n", 2, nil, "(Base one), (Base two)"},
	} {
		t.Run(name, func(t *testing.T) {
			file, base, rev := extending(t, c.routes)
			d, err := EditProject(file, rev, c.i, c.p)
			now := save(t, file, d, err)
			if got := names(now); got != c.want {
				t.Errorf("got %s", got)
			}
			if c.p != nil {
				i := c.i
				if i < 0 {
					i = len(now.Routes) - 1
				}
				if got := now.Routes[i].Project(); !got.same(*c.p) {
					t.Errorf("got %+v", got)
				}
			}
			text, _ := os.ReadFile(file)
			if strings.Contains(string(text), "base/") || !strings.Contains(string(text), "# ours") || !strings.Contains(string(text), "extends: company.yaml") {
				t.Errorf("not only the project changed:\n%s", text)
			}
			if text, _ := os.ReadFile(base); string(text) != companyFile {
				t.Error("the base changed")
			}
		})
	}
}

func TestEditProjectKeepsTheBase(t *testing.T) {
	good := Project{Name: "Docs", From: "gh", To: "gh", Repos: []string{"our/docs"}, Level: "propose"}
	with := func(change func(*Project)) *Project { p := good; change(&p); return &p }
	for name, c := range map[string]struct {
		i    int
		p    *Project
		want string
	}{
		"change a project of the base":    {0, &good, "comes from the base"},
		"change the last one of the base": {1, &good, "comes from the base"},
		"remove a project of the base":    {1, nil, "comes from the base"},
		"behind the end":                  {4, &good, "no such project"},
		"before the start":                {-2, &good, "no such project"},
		"a repo of the base":              {3, with(func(p *Project) { p.Repos = []string{"base/one"} }), "the base already has a route to base/one"},
		"the same in capitals":            {-1, with(func(p *Project) { p.Repos = []string{"Base/One"} }), "the base already has a route to base/one"},
		"more for one that merges alone":  {2, with(func(p *Project) { p.Level = "" }), "only its name"},
		"a higher level":                  {3, with(func(p *Project) { p.Level = "auto" }), "level observe or propose"},
	} {
		file, _, rev := extending(t, ownRoutes)
		if _, err := EditProject(file, rev, c.i, c.p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if now, _ := Revision(file); now != rev {
			t.Errorf("%s: a refused change wrote a file", name)
		}
	}
}

// A page counts the projects of both files. One more in the base would move the change to another project.
func TestAChangedBaseMakesThePageOld(t *testing.T) {
	file, base, rev := extending(t, ownRoutes)
	more := companyFile + "  - { name: Base three, from: { connection: gh }, to: { connection: gh, repos: [base/three] } }\n"
	if err := os.WriteFile(base, []byte(more), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EditProject(file, rev, 3, nil); !errors.Is(err, ErrChanged) {
		t.Error("removed a project by its old number:", err)
	}
	os.Remove(base)
	if now, err := Revision(file); err != nil || now == rev {
		t.Error("a missing base:", err)
	}
}

// The switches of a project go to the right one in our own file, or in the changes file where nobody can
// write ours, and the rules for an extending file hold for both.
func TestAutomationOfAnExtendingFile(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	tries := func(n int) *int { return &n }
	for _, apart := range []bool{false, true} {
		edit := func(routes string, i int, a Automation) (*Draft, string, error) {
			t.Helper()
			file, _, _ := extending(t, routes)
			changes := ChangesFile(filepath.Dir(file))
			if apart {
				if err := os.WriteFile(changes, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rev, err := Revision(file, changes)
			if err != nil {
				t.Fatal(err)
			}
			d, err := EditAutomation(file, rev, i, a, changes)
			return d, file, err
		}
		d, file, err := edit(ownRoutes, 3, Automation{Merge: "propose", Conflicts: true, Close: true, Recover: tries(3)})
		if err != nil || d.Apart != apart {
			t.Fatal(apart, err)
		}
		if err := d.Write(filepath.Join(t.TempDir(), "old.yaml")); err != nil {
			t.Fatal(err)
		}
		c, err := Load(file, ChangesFile(filepath.Dir(file)))
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range c.Routes {
			if (r.Name == "Docs") != r.ResolveConflicts || (r.Recover != nil) != (i == 3) {
				t.Errorf("apart %v: %s: %+v", apart, r.Name, r.Automation())
			}
		}
		for name, x := range map[string]struct {
			routes string
			i      int
			a      Automation
			want   string
		}{
			"a project of the base":      {ownRoutes, 1, Automation{Merge: "propose", Close: true}, ErrBase.Error()},
			"without projects of ours":   {"", 0, Automation{Merge: "propose", Close: true}, ErrBase.Error()},
			"behind the end":             {ownRoutes, 4, Automation{Merge: "propose", Close: true}, "no such project"},
			"more tries than the base":   {ownRoutes, 3, Automation{Merge: "propose", Close: true, Recover: tries(4)}, "limits.repair_rounds of the base allows 3"},
			"auto mode":                  {ownRoutes, 3, Automation{Merge: "propose", Close: true, Auto: true}, "does not set allow_auto_mode"},
			"a merge as soon as it goes": {ownRoutes, 3, Automation{Merge: "auto_now", Close: true}, "does not set allow_auto_mode"},
		} {
			if _, _, err := edit(x.routes, x.i, x.a); err == nil || !strings.Contains(err.Error(), x.want) {
				t.Errorf("apart %v, %s: %v", apart, name, err)
			}
		}
	}
}
