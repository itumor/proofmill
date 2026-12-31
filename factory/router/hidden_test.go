package router

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

const (
	loginFile = ".proofmill/scenarios/login.sh"
	oddFile   = "e2e/it's für alle.sh"
	listFile  = ".proofmill/checks.yaml"
	theList   = "scenarios: [" + loginFile + ", \"" + oddFile + "\"]\n"
)

var secretFiles = []string{loginFile, oddFile}

// copier is a writer that keeps the files it gets, as a real one does, and a check that looks at its work.
type copier struct {
	builder
	seen   []map[string]string // the files of each run
	guides []string
	fed    []string
	change func(run int, dir string) error // more than the text in x

	scope    []string
	verdicts []contract.Evidence // of the check, one for each round; after them it passes
	patches  []string
	clones   []map[string]string
	modes    []fs.FileMode // of oddFile in the clone
}

func contents(dir string) (map[string]string, error) {
	out := map[string]string{}
	return out, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Name() == ".git":
			return fs.SkipDir
		case d.IsDir():
			return nil
		}
		name, _ := filepath.Rel(dir, path)
		b, err := os.ReadFile(path)
		out[name] = string(b)
		return err
	})
}

func (c *copier) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	files, err := contents(r.Source)
	c.seen, c.guides, c.fed = append(c.seen, files), append(c.guides, r.Guide), append(c.fed, r.Feedback)
	n := len(c.seen)
	text := c.writes[min(n, len(c.writes))-1]
	files = maps.Clone(files)
	files["x"] = text
	for name, text := range files {
		to := filepath.Join(r.Result, name)
		mode := fs.FileMode(0o644)
		if info, bad := os.Stat(filepath.Join(r.Source, name)); bad == nil {
			mode = info.Mode().Perm()
		}
		err = errors.Join(err, os.MkdirAll(filepath.Dir(to), 0o755), os.WriteFile(to, []byte(text), mode))
	}
	if c.change != nil {
		err = errors.Join(err, c.change(n, r.Result))
	}
	return ports.Outcome{Usage: contract.Usage{Measured: true}}, err
}

func (c *copier) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, used, err := c.plant.Plan(ctx, in)
	p.Changes[0].Files = append(p.Changes[0].Files, c.scope...)
	return p, used, err
}

func (c *copier) Check(_ context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	files, err := contents(in.Clone)
	c.patches, c.clones = append(c.patches, string(in.Patch)), append(c.clones, files)
	if info, err := os.Stat(filepath.Join(in.Clone, oddFile)); err == nil {
		c.modes = append(c.modes, info.Mode().Perm()&0o100)
	}
	e := contract.Evidence{Name: "c", Result: "passed"}
	if n := len(c.patches); n <= len(c.verdicts) {
		e = c.verdicts[n-1]
	}
	return []contract.Evidence{e}, contract.Usage{}, err
}

// lists starts a factory whose repo has two scenarios, and more files.
func lists(t *testing.T, on bool, c *copier, more map[string]string) *plant {
	t.Helper()
	p := c.plant
	p.start(t)
	p.cfg.Features["tests"] = config.Feature{On: true, Settings: map[string]any{"scenarios": on}}
	p.cfg.Features["audit"] = config.Feature{On: true}
	files := map[string]string{listFile: theList, loginFile: "echo login\n", oddFile: "echo odd\n", "e2e/help.txt": "help\n"}
	maps.Copy(files, more)
	src := filepath.Join(p.dir, "src")
	for name, text := range files {
		mode := fs.FileMode(0o644)
		if name == oddFile {
			mode = 0o755
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0o755), os.WriteFile(filepath.Join(src, name), []byte(text), mode)); err != nil {
			t.Fatal(err)
		}
	}
	p.push(t, "main", "y", "one\n")
	return p
}

func (c *copier) work(t *testing.T) Result {
	t.Helper()
	r := c.router(t)
	r.writer, r.planner, r.checks, r.guide = c, c, []ports.Check{c}, "\n## Pack go\n\nLook at "+loginFile+".\n"
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func TestTheWriterSeesNoScenario(t *testing.T) {
	look := func(t *testing.T, c *copier, runs int) {
		t.Helper()
		if len(c.seen) != runs {
			t.Fatalf("%d runs of the writer, want %d", len(c.seen), runs)
		}
		for i, files := range c.seen {
			for _, f := range secretFiles {
				if _, there := files[f]; there {
					t.Errorf("run %d sees %s", i+1, f)
				}
			}
			for name, text := range files {
				if strings.Contains(text, "echo login") || strings.Contains(text, "echo odd") {
					t.Errorf("run %d sees a scenario in %s", i+1, name)
				}
			}
		}
	}
	t.Run("a change and its repairs", func(t *testing.T) {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n", "2\n", "3\n"}, ci: []string{"failed", "passed"}}},
			verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: "bad"}}}
		lists(t, true, c, nil)
		if r := c.work(t); r.State != "opened" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		look(t, c, 3)
		if c.seen[2]["e2e/help.txt"] != "help\n" || c.seen[2]["x"] != "2\n" {
			t.Errorf("the other files are missing: %q", c.seen[2])
		}
	})
	t.Run("a repair after a conflict", func(t *testing.T) {
		// The newest base brings one more scenario, and the check refuses the merged files.
		const third = "e2e/third.sh"
		c := &copier{builder: builder{plant: &plant{writes: []string{"ours\n", "ours\ntheirs\n", "both\n"}, solves: true}},
			verdicts: []contract.Evidence{{Name: "c", Result: "passed"}, {Name: "c", Result: "failed", Summary: "bad"}}}
		p := lists(t, true, c, nil)
		p.clash = p.merges
		p.then = func() {
			p.push(t, "main", "x", "theirs\n")
			p.push(t, "main", third, "echo third\n")
			p.push(t, "main", listFile, "scenarios: ["+loginFile+", \""+oddFile+"\", "+third+"]\n")
		}
		if r := c.work(t); r.State != "opened" || r.Reason != "" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		look(t, c, 3)
		if _, there := c.seen[2][third]; there {
			t.Error("the repair sees the scenario of the newest base")
		}
		if got := p.file(t, third); got != "echo third" {
			t.Errorf("the scenario of the newest base is %q in the request", got)
		}
	})
}

func TestAHiddenScenarioIsNotInThePatch(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n", "2\n"}}}, verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: "bad"}}}
		lists(t, true, c, map[string]string{".gitattributes": "*.sh text eol=crlf\n"}) // git writes the files in another form than it keeps them
		c.change = func(_ int, dir string) error { return os.RemoveAll(filepath.Join(dir, "e2e/help.txt")) }
		c.scope = []string{"e2e/help.txt"}
		if r := c.work(t); r.State != "opened" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		if len(c.patches) != 2 || len(c.modes) != 2 {
			t.Fatalf("%d patches, %d modes", len(c.patches), len(c.modes))
		}
		for i, p := range c.patches {
			if strings.Contains(p, ".sh") || !strings.Contains(p, "e2e/help.txt") {
				t.Errorf("patch %d: %s", i+1, p)
			}
			if c.clones[i][loginFile] != "echo login\r\n" || c.clones[i][oddFile] != "echo odd\r\n" || c.modes[i] == 0 {
				t.Errorf("the check %d gets no scenario: %q", i+1, c.clones[i])
			}
		}
		if got := c.file(t, loginFile); got != "echo login" {
			t.Errorf("the request has %q", got)
		}
	})
	t.Run("made by the writer", func(t *testing.T) {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}}, scope: []string{"e2e/"},
			verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: "the change edits a scenario"}}}
		lists(t, true, c, nil)
		c.change = func(run int, dir string) error {
			if run > 1 {
				return nil
			}
			return errors.Join(os.MkdirAll(filepath.Join(dir, "e2e"), 0o755), os.WriteFile(filepath.Join(dir, oddFile), []byte("true\n"), 0o755))
		}
		if r := c.work(t); r.State != "opened" {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
		if len(c.patches) != 2 || !strings.Contains(c.patches[0], "-echo odd\n+true\n") || strings.Contains(c.patches[1], "odd") {
			t.Errorf("%q", c.patches)
		}
		if _, there := c.seen[1][oddFile]; there {
			t.Error("the repair sees the file at the path of the scenario")
		}
	})
	t.Run("behind a link", func(t *testing.T) {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 0}}}}}
		lists(t, true, c, nil)
		outside := t.TempDir()
		tree := ""
		c.change = func(_ int, dir string) error {
			tree = dir
			return errors.Join(os.RemoveAll(filepath.Join(dir, "e2e")), os.Mkdir(filepath.Join(dir, "docs"), 0o755), os.Symlink("docs", filepath.Join(dir, "e2e")),
				os.RemoveAll(filepath.Join(dir, ".proofmill/scenarios")), os.Symlink(outside, filepath.Join(dir, ".proofmill/scenarios")))
		}
		r := c.router(t)
		r.writer, r.planner, r.checks = c, c, []ports.Check{c}
		j := &job{Router: r, top: r, tmp: t.TempDir(), ticket: contract.Ticket{Key: "T-1"}}
		u := &unit{repo: "a/app", clone: filepath.Join(j.tmp, "clone"), scope: []string{"x"}}
		c.git(t, j.tmp, "clone", "-q", c.repo, u.clone)
		ctx, done := audit.Watch(t.Context(), c.log, "test", "T-1", 1, 1)
		defer done()
		if state, err := j.write(ctx, u, "", false); state != "refused" || tree == "" {
			t.Errorf("%s: %v", state, err)
		}
		for _, dir := range []string{outside, filepath.Join(tree, "docs")} {
			if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
				t.Errorf("something is behind the link: %v, %v", list, err)
			}
		}
	})
}

func TestTheTaskNamesNoScenario(t *testing.T) {
	c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}}, verdicts: []contract.Evidence{
		{Name: "scenario: " + loginFile, Result: "failed", Summary: "exit code 1", Log: "/work/src/" + loginFile + ": line 3: the login says no"},
		{Name: "scenario: " + oddFile, Result: "failed", Summary: `git: "e2e/it's f\303\274r alle.sh"`, Log: `sh 'e2e/it'\''s für alle.sh'`},
	}}
	lists(t, true, c, nil)
	if r := c.work(t); r.State != "opened" || len(c.fed) != 3 {
		t.Fatalf("%s: %s, %d runs", r.State, r.Reason, len(c.fed))
	}
	for _, text := range append(slices.Clone(c.guides), c.fed[1:]...) {
		if !strings.Contains(text, hiddenNote) {
			t.Errorf("it does not say that scenarios exist: %q", text)
		}
		if strings.Contains(text, "login.sh") || strings.Contains(text, "alle.sh") {
			t.Errorf("it names a scenario: %q", text)
		}
	}
	if c.fed[0] != "" || !strings.Contains(c.guides[0], "## Pack go") || !strings.Contains(c.fed[1], "the login says no") {
		t.Errorf("%q, %q", c.guides[0], c.fed)
	}

	// The task for a conflict in another file.
	c = &copier{builder: builder{plant: &plant{writes: []string{"ours\n", "both\n"}, solves: true}}}
	p := lists(t, true, c, nil)
	p.clash, p.then = p.merges, func() { p.push(t, "main", "x", "theirs\n") }
	if r := c.work(t); r.State != "opened" || r.Reason != "" || len(c.fed) != 2 {
		t.Fatalf("%s: %s, %d runs", r.State, r.Reason, len(c.fed))
	}
	if !strings.Contains(c.fed[1], "x: both sides changed it") || !strings.Contains(c.fed[1], hiddenNote) || strings.Contains(c.guides[1]+c.fed[1], "login.sh") {
		t.Errorf("%q, %q", c.guides[1], c.fed[1])
	}

	u := &unit{hidden: []scenario{{path: "run"}, {path: "run.sh"}}}
	if got := u.nameless("run it: ./run.sh, prerun and running, run"); got != noScenario+" it: ./"+noScenario+", prerun and running, "+noScenario {
		t.Error(got)
	}
}

func TestAScenarioInConflictIsForAPerson(t *testing.T) {
	for name, c := range map[string]struct {
		before, after string // the list in the old and in the newest base
		reason        string
	}{
		"of the old base":              {"scenarios: [x]\n", "scenarios: []\n", "x is a scenario"},
		"of the newest base":           {"scenarios: []\n", "scenarios: [x]\n", "x is a scenario"},
		"the newest list is broken":    {"scenarios: []\n", "scenarios: [../x]\n", "cannot be read"},
		"control: another file":        {"scenarios: [" + loginFile + "]\n", "scenarios: [" + loginFile + "]\n", ""},
		"control: no scenario anymore": {"scenarios: []\n", "scenarios: []\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := &copier{builder: builder{plant: &plant{writes: []string{"ours\n", "both\n"}, solves: true}}}
			p := lists(t, true, w, map[string]string{listFile: c.before, "x": "old\n"})
			p.clash = p.merges
			p.then = func() {
				if c.after != c.before {
					p.push(t, "main", listFile, c.after)
				}
				p.push(t, "main", "x", "theirs\n")
			}
			r := w.work(t)
			seen, _ := p.conflicts(t)
			if r.State != "opened" || !strings.Contains(r.Reason, c.reason) || (r.Reason == "") != (c.reason == "") {
				t.Fatalf("%s: %s", r.State, r.Reason)
			}
			runs, records, x := 1, "found kept", "ours"
			if c.reason == "" {
				runs, records, x = 2, "found solved", "both"
			}
			if len(w.seen) != runs || strings.Join(seen, " ") != records || p.file(t, "x") != x {
				t.Errorf("%d runs of the writer, records %q, x is %q", len(w.seen), seen, p.file(t, "x"))
			}
		})
	}
}

func TestABrokenScenarioListStartsNoWriter(t *testing.T) {
	for name, text := range map[string]string{
		"no path":          "scenarios: [../login.sh]\n",
		"no YAML":          "scenarios: [\n",
		"an unknown field": "scenario: [" + loginFile + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}}}
			lists(t, true, c, map[string]string{listFile: text})
			if r := c.work(t); r.State != "refused" || !strings.Contains(r.Reason, "the list of scenarios in "+listFile+" cannot be read") || len(c.seen) != 0 {
				t.Errorf("%s: %s, %d runs", r.State, r.Reason, len(c.seen))
			}
		})
	}
	t.Run("before the writer of another repo", func(t *testing.T) { // all repos are prepared first
		c := &copier{builder: builder{plant: &plant{}}}
		lists(t, true, c, map[string]string{listFile: "scenarios: [../login.sh]\n"})
		r := c.router(t)
		j := &job{Router: r, top: r, ticket: contract.Ticket{Key: "T-1"}, plan: contract.Plan{Changes: []contract.Change{{Repo: "a/app"}}}}
		state, err := j.prepare(t.Context())
		os.RemoveAll(j.tmp)
		if state != "refused" || err == nil || len(j.units) != 0 {
			t.Errorf("%s: %v", state, err)
		}
	})
	link := func(t *testing.T, to string) *copier {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}}}
		p := lists(t, true, c, map[string]string{"lists/a.yaml": theList})
		at := filepath.Join(p.dir, "src", listFile)
		if err := errors.Join(os.Remove(at), os.Symlink(to, at)); err != nil {
			t.Fatal(err)
		}
		p.push(t, "main", "y", "two\n")
		return c
	}
	t.Run("a link out of the repo", func(t *testing.T) {
		c := link(t, "/etc/hostname")
		if r := c.work(t); r.State != "refused" || len(c.seen) != 0 {
			t.Errorf("%s: %s, %d runs", r.State, r.Reason, len(c.seen))
		}
	})
	t.Run("control: a link in the repo", func(t *testing.T) { // the checks follow it too
		c := link(t, "../lists/a.yaml")
		j := &job{Router: c.router(t)}
		if list, err := j.scenarios(t.Context(), c.repo, "main"); err != nil || len(list) != 2 || list[0].mode == 0 || list[1].mode == 0 {
			t.Errorf("%+v, %v", list, err)
		}
	})
	t.Run("control: no list", func(t *testing.T) {
		c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}}}
		p := c.plant
		p.start(t)
		p.cfg.Features["tests"] = config.Feature{On: true, Settings: map[string]any{"scenarios": true}}
		if r := c.work(t); r.State != "opened" || strings.Contains(c.guides[0], "idden") {
			t.Errorf("%s: %s", r.State, r.Reason)
		}
	})
}

func TestScenariosOffHideNothing(t *testing.T) {
	for name, feature := range map[string]config.Feature{
		"not set":   {On: true},
		"false":     {On: true, Settings: map[string]any{"scenarios": false}},
		"tests off": {Settings: map[string]any{"scenarios": true}},
	} {
		t.Run(name, func(t *testing.T) {
			c := &copier{builder: builder{plant: &plant{writes: []string{"1\n"}}},
				verdicts: []contract.Evidence{{Name: "c", Result: "failed", Summary: "look at " + loginFile}}}
			p := lists(t, false, c, nil)
			p.cfg.Features["tests"] = feature
			if r := c.work(t); r.State != "opened" || len(c.seen) != 2 {
				t.Fatalf("%s: %s, %d runs", r.State, r.Reason, len(c.seen))
			}
			for i, files := range c.seen {
				if files[loginFile] != "echo login\n" || files[oddFile] != "echo odd\n" {
					t.Errorf("run %d: %q", i+1, files)
				}
				if want := "\n## Pack go\n\nLook at " + loginFile + ".\n"; c.guides[i] != want {
					t.Errorf("the guide is %q", c.guides[i])
				}
			}
			if want := "refused: check \"c\" failed with look at " + loginFile + "\n\nc: look at " + loginFile + "\n"; c.fed[0] != "" || c.fed[1] != want {
				t.Errorf("the feedback is %q", c.fed)
			}
			// The list is not read, so a broken one does not matter here.
			j := &job{Router: c.router(t)}
			if list, err := j.scenarios(t.Context(), "/nowhere", "HEAD"); list != nil || err != nil {
				t.Errorf("%+v, %v", list, err)
			}
		})
	}
}

// A dark project runs its scenarios although the settings do not name them, so its writer must not see them either.
func TestTheWriterOfADarkProjectSeesNoScenario(t *testing.T) {
	for mode, hidden := range map[string]bool{"dark": true, "": false} {
		t.Run(mode, func(t *testing.T) {
			c := &copier{builder: builder{plant: &plant{writes: []string{"one\n"}}}}
			lists(t, false, c, nil)
			r := c.router(t)
			r.route.Mode = mode
			r.writer, r.planner, r.checks = c, c, []ports.Check{c}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if got := r.Results()[0]; got.State != "opened" || len(c.seen) != 1 {
				t.Fatalf("%s: %s, %d runs of the writer", got.State, got.Reason, len(c.seen))
			}
			for _, f := range secretFiles {
				if _, there := c.seen[0][f]; there == hidden {
					t.Errorf("the writer sees %s: %v", f, there)
				}
			}
		})
	}
}
