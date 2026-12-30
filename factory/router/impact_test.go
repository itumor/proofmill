package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// village is a plant whose repo holds Go packages, and whose forge keeps what it is told.
type village struct {
	*plant
	change map[string]string // what the writer writes; an empty text removes the file
	bodies []string
	stored []string // the text of the unit in the outbox at that moment
}

func (v *village) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	var files []string
	for name := range v.change {
		files = append(files, name)
	}
	return contract.Plan{Scope: "s", RiskClass: "dependency", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/app", Files: files}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "true"}}}, contract.Usage{Measured: true}, nil
}

func (v *village) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	boxes, _ := filepath.Glob(filepath.Join(v.dir, "route", "tickets", "*", "job.json"))
	for _, name := range boxes {
		var b box
		if raw, err := os.ReadFile(name); err != nil {
			return ports.Request{}, err
		} else if err := json.Unmarshal(raw, &b); err != nil {
			return ports.Request{}, err
		}
		v.stored = append(v.stored, b.Units[0].Text)
	}
	v.bodies = append(v.bodies, in.Body)
	return v.plant.Open(ctx, in)
}

type mason struct {
	ports.Sandbox
	*village
}

func (m mason) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	m.fed = append(m.fed, r.Feedback)
	err := filepath.WalkDir(r.Source, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.Source, name)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(r.Result, rel), 0o700)
		}
		b, err := os.ReadFile(name)
		return errors.Join(err, os.WriteFile(filepath.Join(r.Result, rel), b, 0o644))
	})
	for name, text := range m.change {
		if name = filepath.Join(r.Result, name); text == "" {
			err = errors.Join(err, os.Remove(name))
		} else {
			err = errors.Join(err, os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o644))
		}
	}
	return ports.Outcome{Usage: contract.Usage{Measured: true}}, err
}

func newVillage(t *testing.T, on bool, change map[string]string) *village {
	t.Helper()
	v := &village{plant: &plant{cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 0}}}, change: change}
	v.start(t)
	v.set(on)
	src := filepath.Join(v.dir, "src")
	for name, text := range map[string]string{
		"go.mod":              "// the app\nmodule example.com/app // here\n\ngo 1.26\n",
		"app.go":              "package app\n",
		"README.md":           "one\n",
		"core/core.go":        "package core\n",
		"core/core_test.go":   "package core_test\n\nimport _ \"example.com/app/core\"\n",
		"web/web.go":          "package web\n\nimport (\n\t\"fmt\"\n\n\tc \"example.com/app/core\"\n)\n\nvar _ = fmt.Sprint(c.X)\n",
		"other/other.go":      "package other\n\nimport _ \"example.com/app/web\"\n",
		"web/testdata/t.go":   "package t\n\nimport _ \"example.com/app/core\"\n",
		"tool/go.mod":         "module \"example.com/tool\"\n",
		"tool/cmd/x/main.go":  "package main\n\nimport _ \"example.com/app/core\"\n",
		"tool/lib/lib.go":     "package lib\n",
		"tool/cmd/y/main.go":  "package main\n\nimport _ \"example.com/tool/lib\"\n",
		"vendor/v.org/v/v.go": "package v\n",
		"useful/useful.go":    "package useful\n\nimport _ \"v.org/v\"\n",
		"root/root.go":        "package root\n\nimport _ \"example.com/app\"\n",
	} {
		name = filepath.Join(src, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "-A", "-f"}, {"-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "-m", "two"}, {"push", "-q", v.repo, "main"}} {
		if out, err := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	return v
}

func (v *village) set(on bool) {
	s := map[string]any{"on": true}
	if on {
		s["impact"] = true
	}
	v.cfg.Features["request"] = config.Feature{On: true, Settings: s}
}

func (v *village) deliver(t *testing.T) Result {
	t.Helper()
	r := v.router(t)
	r.planner, r.forge, r.writer = v, v, mason{village: v}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

// line delivers the change and returns the only line of the request about its impact.
func (v *village) line(t *testing.T) string {
	t.Helper()
	if r := v.deliver(t); r.State != "opened" || len(v.bodies) != 1 {
		t.Fatalf("%s: %s, %d requests", r.State, r.Reason, len(v.bodies))
	}
	rest, ok := strings.CutPrefix(v.bodies[0], v.stored[0])
	if !ok || strings.Count(rest, "Impact:") != 1 || strings.Count(strings.TrimSpace(rest), "\n") != 0 {
		t.Fatalf("the request adds %q", rest)
	}
	return strings.TrimSpace(rest)
}

func TestImpactNamesTheImporter(t *testing.T) {
	for name, c := range map[string]struct {
		change map[string]string
		want   string
	}{
		"a package":            {map[string]string{"core/core.go": "package core\n\nvar X = 1\n"}, "`example.com/app/web`, `example.com/tool/cmd/x`"},
		"a new file in it":     {map[string]string{"web/more.go": "package web\n"}, "`example.com/app/other`"},
		"a removed package":    {map[string]string{"web/web.go": ""}, "`example.com/app/other`"},
		"the root":             {map[string]string{"app.go": "package app\n\nvar X = 1\n"}, "`example.com/app/root`"},
		"of another module":    {map[string]string{"tool/lib/lib.go": "package lib\n\nvar X = 1\n"}, "`example.com/tool/cmd/y`"},
		"a vendored one":       {map[string]string{"vendor/v.org/v/v.go": "package v\n\nvar X = 1\n"}, "`example.com/app/useful`"},
		"nobody imports it":    {map[string]string{"other/other.go": "package other\n"}, "no importer found"},
		"an importer is new":   {map[string]string{"other/other.go": "package other\n", "new/new.go": "package n\n\nimport _ \"example.com/app/other\"\n"}, "`example.com/app/new`"},
		"another file as well": {map[string]string{"web/web.go": "package web\n", "README.md": "two\n"}, "`example.com/app/other`, unknown"},
		"a broken Go file":     {map[string]string{"web/web.go": "package web\n", "new/new.go": "no Go\n"}, "`example.com/app/other`, unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := newVillage(t, true, c.change).line(t), "Impact: "+c.want+" (may be incomplete)"; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

func TestImpactOfAnotherFileIsUnknown(t *testing.T) {
	for _, name := range []string{"README.md", "web/page.html", "web/testdata/t.go", "go.mod"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVillage(t, true, map[string]string{name: "module example.com/app\n\n// two\n"})
			if got := v.line(t); got != "Impact: unknown (may be incomplete)" {
				t.Error(got)
			}
		})
	}
}

func TestImpactOffChangesNothing(t *testing.T) {
	v := newVillage(t, false, map[string]string{"core/core.go": "package core\n\nvar X = 1\n"})
	if r := v.deliver(t); r.State != "opened" || len(v.bodies) != 1 {
		t.Fatalf("%s: %s, %d requests", r.State, r.Reason, len(v.bodies))
	}
	if v.bodies[0] != v.stored[0] || strings.Contains(v.bodies[0], "Impact:") {
		t.Errorf("the request text is not the stored one: %q", v.bodies[0])
	}
}

// The forge is away, and somebody turns the setting on. The next run has no clone, does no work again
// and still finds the importers.
func TestImpactAfterARestart(t *testing.T) {
	v := newVillage(t, false, map[string]string{"core/core.go": "package core\n\nvar X = 1\n"})
	v.open = step{n: 1, err: errors.New("dial tcp 127.0.0.1:1: connect: connection refused")}
	if r := v.deliver(t); r.State != "failed" {
		t.Fatalf("control: %s: %s", r.State, r.Reason)
	}
	v.set(true)
	r := v.deliver(t)
	if r.State != "opened" || len(v.fed) != 1 || len(v.bodies) != 2 || !strings.Contains(v.bodies[1], "\nImpact: `example.com/app/web`, ") {
		t.Fatalf("%s: %s, %d runs of the writer, requests %q", r.State, r.Reason, len(v.fed), v.bodies)
	}
	v.set(false) // the switch makes no new work out of a finished ticket
	if v.deliver(t); len(v.fed) != 1 || len(v.bodies) != 2 {
		t.Errorf("%d runs of the writer, %d requests", len(v.fed), len(v.bodies))
	}
}

func TestImpactThatFailsIsUnknown(t *testing.T) {
	j := &job{ticket: contract.Ticket{Key: "T-1"}}
	if got := j.impact(t.Context(), t.TempDir(), boxUnit{Git: "0.git", Commit: "gone"}); got != "Impact: unknown (may be incomplete)" {
		t.Error(got)
	}
}

func TestImpactShowsNamesAsText(t *testing.T) {
	got := impactLine([]string{"a`b\n\n@team [x](https://x.example)\u202e fixes ABC-1"}, true)
	if strings.Count(got, "`") != 2 || strings.ContainsAny(got, "\n\u202e") || strings.Contains(got, "@team") || strings.Contains(got, "https://") {
		t.Errorf("%q", got)
	}
	names := make([]string, 1000)
	for i := range names {
		names[i] = "example.com/a/long/name"
	}
	if got := impactLine(names, true); len(got) > impactText+1000 || !strings.HasSuffix(got, " more (may be incomplete)") {
		t.Errorf("%d bytes: %q", len(got), got)
	}
}
