package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// messy is written by a person: blank lines, odd spaces, all quotes, long lines and comments between blocks.
const messy = `# our factory

version:   1


connections:

  # the forge
  gh:
    type:  gitea     # self-hosted
    url: 'https://git.example.com'

    token:   "env:PROOFMILL_X"   # a very long comment that goes on and on, far behind the place where a library would like to break a line
    ca_file: own.pem

  old: { type: gitea,   url: "https://old.example.com", token: 'env:PROOFMILL_OLD' }   # flow
  tickets: { type: file,   path: ./tickets }


# ---- projects ----

routes:

  # the shop
  - name:  "Shop"
    from: { connection: tickets }

    to: { connection: gh, repos: [ shop/web,shop/api ] }
    pack:
      - go
      # - node

  # the machines
  - from:
      connection: gh
      path: ops/tickets
      labels: [ factory ]
    # where the code goes
    to:
      connection: gh
      repos: [ops/infra]

    # recover: 2

  - from: { connection:   gh, labels: [ docs ] }

    recover:   1   # it is flaky

    autonomy:  'auto'
    # nobody reads them
    close_ticket:  false
    to: { connection: gh,   repos: [ docs/old ] }

  # - name: not yet
  #   from: { connection: gh }

models:
    writer:
        harness: opencode
        provider:   anthropic

        model: 'm'   # cheap
        key: "env:PROOFMILL_MODEL_KEY"

limits:
  parallel:   2     # two is enough

  usd_per_run: 5
# the end
`

const lastProject = "    to: { connection: gh,   repos: [ docs/old ] }\n"

const oldShop = `    to: { connection: gh, repos: [ shop/web,shop/api ] }
`

const oldMachines = `  # the machines
  - from:
      connection: gh
      path: ops/tickets
      labels: [ factory ]
    # where the code goes
    to:
      connection: gh
      repos: [ops/infra]

    # recover: 2
`

type rewriting struct {
	edit     func(file, rev string) (*Draft, error)
	old, new string // the only lines that differ
}

func project(i int, p *Project) func(string, string) (*Draft, error) {
	return func(file, rev string) (*Draft, error) { return EditProject(file, rev, i, p) }
}

func automation(i int, a Automation) func(string, string) (*Draft, error) {
	return func(file, rev string) (*Draft, error) { return EditAutomation(file, rev, i, a) }
}

func connection(name string, c *Connection) func(string, string) (*Draft, error) {
	return func(file, rev string) (*Draft, error) { return EditConnection(file, rev, name, c) }
}

func rewritings() map[string]rewriting {
	shop := Project{Name: "Shop", From: "tickets", To: "gh", Repos: []string{"shop/web"}, Packs: []string{"go"}, Level: "propose"}
	machines := Project{Name: "Machines", From: "gh", Path: "ops/work", Labels: []string{"factory"}, To: "gh", Repos: []string{"ops/infra"}, Level: "propose"}
	docs := Project{Name: "Docs", From: "gh", To: "gh", Repos: []string{"docs/site"}, Level: "propose"}
	gh := Connection{Type: "gitea", URL: "https://git.example.com", Token: "env:" + "PROOFMILL_NEW"}
	old := Connection{Type: "gitea", URL: "https://old.example.com", Token: "env:" + "PROOFMILL_OLD", Path: "a/b"}
	hub := Connection{Type: "github", Token: "env:" + "PROOFMILL_HUB"}
	writer := Model{Harness: "opencode", Provider: "anthropic", Model: "better", Key: "env:" + "PROOFMILL_MODEL_KEY"}
	twice := 2
	const behind = "\n    # recover: 2\n"
	return map[string]rewriting{
		"set the automation": {automation(0, Automation{Recover: &twice, Merge: "auto"}), "      # - node\n", "      # - node\n    recover: 2\n    autonomy: auto\n    close_ticket: false\n"},
		"change the automation": {automation(2, Automation{Recover: &twice, Merge: "propose", Close: true}), `    recover:   1   # it is flaky

    autonomy:  'auto'
    # nobody reads them
    close_ticket:  false
`, "    recover: 2 # it is flaky\n\n"},
		"change a project":        {project(0, &shop), oldShop, "    to: {connection: gh, repos: [shop/web]}\n"},
		"change the last project": {project(1, &machines), oldMachines, strings.NewReplacer("ops/tickets", "ops/work", behind, "    name: Machines\n"+behind).Replace(oldMachines)},
		"add a project": {project(-1, &docs), lastProject, lastProject + `  - name: Docs
    from:
      connection: gh
    to:
      connection: gh
      repos: [docs/site]
`},
		"remove a project":       {project(1, nil), oldMachines, ""},
		"change a connection":    {connection("gh", &gh), `    token:   "env:PROOFMILL_X"   #`, "    token: env:PROOFMILL_NEW #"},
		"change one in one line": {connection("old", &old), `  old: { type: gitea,   url: "https://old.example.com", token: 'env:PROOFMILL_OLD' }   # flow`, `  old: {type: gitea, url: "https://old.example.com", token: 'env:PROOFMILL_OLD', path: a/b} # flow`},
		"add a connection":       {connection("hub", &hub), "path: ./tickets }\n", "path: ./tickets }\n  hub:\n    type: github\n    token: env:PROOFMILL_HUB\n"},
		"remove a connection":    {connection("old", nil), `  old: { type: gitea,   url: "https://old.example.com", token: 'env:PROOFMILL_OLD' }   # flow` + "\n", ""},
		"change a model":         {func(f, r string) (*Draft, error) { return EditModels(f, r, map[string]Model{"writer": writer}) }, "        model: 'm'   # cheap\n", "        model: better # cheap\n"},
		"change a limit": {func(f, r string) (*Draft, error) {
			return EditLimits(f, r, map[string]float64{"parallel": 3, "usd_per_run": 5})
		}, "  parallel:   2     # two is enough\n", "  parallel: 3 # two is enough\n"},
		"add a limit": {func(f, r string) (*Draft, error) {
			return EditLimits(f, r, map[string]float64{"parallel": 2, "usd_per_run": 5, "open_requests": 4})
		}, "  usd_per_run: 5\n", "  usd_per_run: 5\n  open_requests: 4\n"},
		"take a limit away": {func(f, r string) (*Draft, error) { return EditLimits(f, r, map[string]float64{"parallel": 2}) }, "  usd_per_run: 5\n", ""},
	}
}

// The rest of the file stays byte for byte, in each form that a file can have.
func TestOnlyTheChangedLines(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	for form, as := range map[string]func(string) string{
		"unix":           func(s string) string { return s },
		"windows":        crlf,
		"no end":         func(s string) string { return strings.TrimSuffix(s, "\n# the end\n") },
		"no end windows": func(s string) string { return crlf(strings.TrimSuffix(s, "\n# the end\n")) },
		"marks":          func(s string) string { return "---\n" + s + "...\n" },
	} {
		for name, c := range rewritings() {
			t.Run(form+"/"+name, func(t *testing.T) {
				if strings.Count(messy, c.old) != 1 {
					t.Fatal("the sample does not hold these lines once")
				}
				file, rev := written(t, as(messy))
				d, err := c.edit(file, rev)
				save(t, file, d, err)
				got, _ := os.ReadFile(file)
				if want := as(strings.Replace(messy, c.old, c.new, 1)); string(got) != want {
					t.Error(firstDifference(string(got), want))
				}
			})
		}
	}
}

func firstDifference(got, want string) string {
	a, b := strings.SplitAfter(got, "\n"), strings.SplitAfter(want, "\n")
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return fmt.Sprintf("from line %d on, got %q\nwant %q", i+1, a[i:min(i+6, len(a))], b[i:min(i+6, len(b))])
}

// Forms that a small edit cannot do safely. The settings must be right all the same, and no comment is lost.
func TestUnusualForms(t *testing.T) {
	docs := Project{Name: "Docs", From: "gh", To: "gh", Repos: []string{"docs/site"}, Level: "propose"}
	const head = "version: 1\n\n# ours\nconnections: { gh: { type: gitea, url: 'https://git.example.com', token: 'env:PROOFMILL_X' } }\n\n"
	for name, c := range map[string]struct {
		routes string
		keeps  string
	}{
		"all in one line":   {"routes: [ { name: Shop, from: { connection: gh }, to: { connection: gh, repos: [a/b] } } ] # all\n\n\nlimits: { parallel: 2 }\n", "\n\nlimits: { parallel: 2 }\n"},
		"list without room": {"routes:\n- name: Shop\n  from: {connection:   gh}\n  to: {connection: gh, repos: [a/b]}\n\n# models come next\nlimits:   { parallel: 2 }\n", "  from: {connection:   gh}\n  to: {connection: gh, repos: [a/b]}\n- name: Docs"},
		"an anchor":         {"routes:\n  - name: Shop\n    from: &f { connection:   gh }\n    to: { connection: gh, repos: [a/b] }\n\n  - name: Second\n    from: *f\n    to: { connection: gh, repos: [a/c] }\n\n# end\n", "    from: *f\n    to: { connection: gh, repos: [a/c] }\n  - name: Docs"},
		"a dash alone":      {"routes:\n  -\n    name: Shop\n    from: { connection:   gh }\n    to: { connection: gh, repos: [a/b] }\n\n# end\n", "  - name: Docs\n"},
		"a block of text":   {"routes:\n  - from:\n      connection: gh\n      query: |\n        a\n        # b\n\n    to: { connection: gh,  repos: [a/b] }\n    name: Shop\n", "      query: |\n        a\n        # b\n\n    to: { connection: gh,  repos: [a/b] }\n"},
		"quoted keys":       {"\"routes\":\n  - \"name\":   Shop\n    ? from\n    : { connection: gh }\n    to: { connection: gh, repos: [a/b] }\n", "- \"name\":   Shop\n    ? from\n"},
		"strange breaks":    {"routes:\n  - name: \"Sh\u2028op\"\n    from: { connection: gh }\n    to: { connection: gh, repos: [a/b] }\n", "Docs"},
	} {
		t.Run(name, func(t *testing.T) {
			file, rev := written(t, head+c.routes)
			was, err := Load(file)
			if err != nil {
				t.Fatal(err)
			}
			d, err := EditProject(file, rev, -1, &docs)
			now := save(t, file, d, err)
			text, _ := os.ReadFile(file)
			if n := len(was.Routes); len(now.Routes) != n+1 || !equal(now.Routes[:n], was.Routes) || !now.Routes[n].Project().same(docs) {
				t.Errorf("%+v", now.Routes)
			}
			if !strings.Contains(string(text), c.keeps) || !strings.Contains(string(text), "# ours") || remarks(string(text)) != remarks(head+c.routes) {
				t.Errorf("%s", text)
			}
			// And away again.
			rev, _ = Revision(file)
			d, err = EditProject(file, rev, len(was.Routes), nil)
			if now := save(t, file, d, err); !equal(now.Routes, was.Routes) {
				t.Errorf("%+v", now.Routes)
			}
		})
	}
}

// A change inside a block of text must not leave a part of it behind.
func TestChangeABlockOfText(t *testing.T) {
	const text = "version: 1\n\nconnections:\n  gh: { type: gitea, url: https://git.example.com, token: 'env:PROOFMILL_X' }\nroutes:\n  - name: Shop\n    from:\n      connection: gh\n      query: |\n        a\n        # b\n\n    # to here\n    to: { connection: gh,  repos: [a/b] }\n"
	file, rev := written(t, text)
	d, err := EditProject(file, rev, 0, &Project{Name: "Shop", From: "gh", Query: "c", To: "gh", Repos: []string{"a/b"}, Level: "propose"})
	save(t, file, d, err)
	if got, _ := os.ReadFile(file); string(got) != strings.Replace(text, "|\n        a\n        # b\n", "c\n", 1) {
		t.Errorf("%s", got)
	}
}

func TestAddToAnEmptyList(t *testing.T) {
	for _, routes := range []string{"routes:\n\nlimits:   { parallel: 2 }\n", "routes: []\n\nlimits:   { parallel: 2 }\n"} {
		file, _, rev := extending(t, "\n"+routes)
		d, err := EditProject(file, rev, -1, &Project{Name: "New", From: "gh", To: "gh", Repos: []string{"our/new"}, Level: "propose"})
		save(t, file, d, err)
		got, _ := os.ReadFile(file)
		if !strings.HasPrefix(string(got), "# ours\nversion: 1\nextends: company.yaml\n\nroutes:\n  - name: New\n") || !strings.HasSuffix(string(got), "repos: [our/new]\n\nlimits:   { parallel: 2 }\n") {
			t.Errorf("%s", got)
		}
	}
}
