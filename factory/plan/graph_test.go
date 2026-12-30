package plan

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// repos is a forge with one folder for each repo.
type repos struct {
	ports.Forge
	dir string
}

func (r repos) Base(context.Context, string) (string, error) { return "main", nil }
func (r repos) Remote(repo string) (url string, env, secrets []string) {
	return filepath.Join(r.dir, repo), nil, nil
}

var graphRemotes string

func init() {
	ports.Register("request", "graph-test", func(ports.Env) (ports.Forge, error) { return repos{dir: graphRemotes}, nil })
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

var graphFiles = map[string]string{
	"a/app/go.mod":             "module example.com/app\n",
	"a/app/main.go":            "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/app/store\"\n\t\"example.com/lib/v2/text\"\n)\n",
	"a/app/store/store.go":     "package store\n",
	"a/app/store/x_test.go":    "package store_test\n\nimport \"example.com/lib/v2\"\n",
	"a/app/broken.go":          "package main\n\nimport \"fmt\n",
	"a/app/testdata/bad.go":    "not Go",
	"a/app/tools/go.mod":       "module example.com/app/tools\n",
	"a/app/tools/gen/gen.go":   "package gen\n\nimport \"example.com/application\"\n",
	"b/lib/go.mod":             "module example.com/lib/v2\n",
	"b/lib/lib.go":             "package lib\n",
	"b/lib/text/text.go":       "package text\n\nimport \"example.com/lib/v2\"\n",
	"b/lib/vendor/x.y/z/z.go":  "package z\n",
	"b/lib/nomodule/go.mod":    "what is this\n",
	"b/lib/nomodule/n/name.go": "package n\n",
}

// twoRepos is a planner for a route with the repos a/app and b/lib. The first imports the second.
func twoRepos(t *testing.T, f *fake, graph bool) (planner, ports.PlanIn) {
	t.Helper()
	graphRemotes = t.TempDir()
	for name, body := range graphFiles {
		p := filepath.Join(graphRemotes, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Links that lead out of the repo: nothing behind them may get into the graph.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.go"), []byte("package secret\n\nimport \"example.com/secret\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"a/app/folder": outside, "a/app/link.go": filepath.Join(outside, "secret.go")} {
		if err := os.Symlink(to, filepath.Join(graphRemotes, link)); err != nil {
			t.Fatal(err)
		}
	}
	in := ports.PlanIn{Repos: []string{"a/app", "b/lib"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Body: "b", Author: "x", URL: "u"}}
	for _, r := range in.Repos {
		dir := filepath.Join(graphRemotes, r)
		gitIn(t, dir, "init", "-q", "-b", "main")
		gitIn(t, dir, "add", "-f", ".")
		gitIn(t, dir, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qm", "x")
	}
	current = f
	on := func(name string) config.Feature {
		return config.Feature{On: true, Settings: map[string]any{"provider": name}}
	}
	return planner{graph: graph, env: ports.Env{Config: &config.Config{Features: map[string]config.Feature{
		"sandbox": on("plan-test"), "model_choice": on("plan-test"), "request": on("graph-test")}}}}, in
}

func graphAnswer() string {
	return strings.Replace(text("main.go", "go test ./..."), "a/b", "a/app", 1)
}

const plainList = "\n## Repositories\n\n- \"a/app\" in `repos/a/app`\n- \"b/lib\" in `repos/b/lib`\n"

func TestGraphOn(t *testing.T) {
	var g graph
	var raw, folder string
	f := &fake{answers: []string{graphAnswer()}}
	f.check = func(src string) {
		folder = src
		b, err := os.ReadFile(filepath.Join(src, "graph.json"))
		if err != nil {
			t.Error(err)
			return
		}
		raw = string(b)
		if err := json.Unmarshal(b, &g); err != nil {
			t.Error(err)
		}
		for _, r := range []string{"a/app", "b/lib"} {
			if s := gitIn(t, filepath.Join(src, "repos", r), "status", "--porcelain", "--ignored"); s != "" {
				t.Errorf("the graph changed %s: %s", r, s)
			}
		}
	}
	p, in := twoRepos(t, f, true)
	if _, _, err := p.Plan(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	rest, ok := strings.CutPrefix(f.seen[0], prompt+plainList)
	if !ok || !strings.HasPrefix(rest, "- `graph.json`") || strings.Count(rest, "\n") != 1 {
		t.Errorf("want one more line that names the file: %q", rest)
	}
	if !strings.Contains(g.Note, "may be incomplete") {
		t.Error("the file does not say that it may be incomplete:", g.Note)
	}
	if strings.Contains(raw, "secret") {
		t.Error("a link led out of the repo:", raw)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Error("the graph is still there after the run:", err)
	}

	nodes := map[string]string{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n.Kind + " " + n.Import
		if (n.Kind == "unknown") != (n.Error != "") {
			t.Errorf("only an unknown node has an error: %+v", n)
		}
	}
	same(t, "nodes", nodes, map[string]string{
		"a/app:.":               "package example.com/app",
		"a/app:store":           "package example.com/app/store",
		"a/app:tools/gen":       "package example.com/app/tools/gen",
		"a/app:broken.go":       "unknown ",
		"b/lib:.":               "package example.com/lib/v2",
		"b/lib:text":            "package example.com/lib/v2/text",
		"b/lib:nomodule/go.mod": "unknown ",
		"b/lib:nomodule/n":      "package ",
	})
	edges := map[string]string{}
	for _, e := range g.Edges {
		mark := e.To
		if e.CrossRepo {
			mark += " cross"
		}
		if e.TestOnly {
			mark += " test"
		}
		edges[e.From+" "+e.Import] = mark
	}
	same(t, "edges", edges, map[string]string{
		"a/app:. fmt":                             "fmt",
		"a/app:. example.com/app/store":           "a/app:store",
		"a/app:. example.com/lib/v2/text":         "b/lib:text cross",
		"a/app:store example.com/lib/v2":          "b/lib:. cross test",
		"a/app:tools/gen example.com/application": "example.com/application",
		"b/lib:text example.com/lib/v2":           "b/lib:.",
	})
}

func same(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s: %q is %q, want %q", what, k, g, v)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: %q (%q) is too much", what, k, v)
		}
	}
}

func TestGraphOff(t *testing.T) {
	f := &fake{answers: []string{graphAnswer()}}
	f.check = func(src string) {
		err := filepath.WalkDir(src, func(p string, _ os.DirEntry, err error) error {
			if filepath.Base(p) == "graph.json" {
				t.Error("there is a graph:", p)
			}
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}
	p, in := twoRepos(t, f, false)
	if _, _, err := p.Plan(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if len(f.seen) != 1 || f.seen[0] != prompt+plainList {
		t.Errorf("the prompt changed: %q", f.seen)
	}
}

func TestGraphSetting(t *testing.T) {
	for _, c := range []struct {
		plan string
		on   bool
		bad  bool
	}{
		{plan: "{ on: true, graph: true }", on: true},
		{plan: "{ on: true, graph: false }"},
		{plan: "{ on: true }"},
		{plan: "{ on: true, graph: often }", bad: true},
		{plan: "{ on: true, graph: 1 }", bad: true},
	} {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		if err := os.WriteFile(file, []byte(`version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: http://127.0.0.1:1, token: env:PROOFMILL_TEST }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/b] }
features:
  plan: `+c.plan+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		conf, err := config.Load(file)
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "graph") {
				t.Errorf("%s: want a refusal that names the setting, got %v", c.plan, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.plan, err)
			continue
		}
		made, err := newPlanner(ports.Env{Config: conf, Route: conf.Routes[0], Settings: conf.Feature("plan").Settings})
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := made.(planner); !ok || p.graph != c.on {
			t.Errorf("%s: the graph of the planner is %v", c.plan, p.graph)
		}
	}
}
