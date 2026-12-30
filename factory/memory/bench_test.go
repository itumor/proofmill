package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
)

// stage is every port of one version of the settings. It says what each job costs and how its check ends.
type stage struct {
	*fake
	usd    float64
	check  func(key string) string
	broken string // the job whose check cannot run
	runs   []ports.Run
	saw    []string // the files that each writer got, with the text of README
}

func (s *stage) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, _, err := s.fake.Plan(ctx, in)
	return p, contract.Usage{USD: s.usd, InputTokens: 1, Measured: true}, err
}

func (s *stage) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	s.runs = append(s.runs, r)
	saw, _ := os.ReadFile(filepath.Join(r.Source, "README"))
	err := filepath.WalkDir(r.Source, func(p string, d os.DirEntry, err error) error {
		name, _ := filepath.Rel(r.Source, p)
		if err != nil {
			return err
		}
		if name == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(r.Result, name), 0o700)
		}
		saw = append(saw, " "+name...)
		b, err := os.ReadFile(p)
		return errors.Join(err, os.WriteFile(filepath.Join(r.Result, name), b, 0o600))
	})
	s.saw = append(s.saw, string(saw))
	return ports.Outcome{}, errors.Join(err, os.WriteFile(filepath.Join(r.Result, "x.txt"), []byte("hello\n"), 0o600))
}

func (s *stage) Check(_ context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	if in.Job == s.broken {
		return nil, contract.Usage{}, errors.New("the check cannot run")
	}
	return []contract.Evidence{{Name: "t", Result: s.check(in.Job)}}, contract.Usage{}, nil
}

func (s *stage) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }
func (s *stage) Approved(context.Context, contract.Ticket, contract.Plan) (ports.Decision, error) {
	return ports.Decision{}, nil
}
func (s *stage) Opened(context.Context, ports.Opened) (ports.Decision, error) {
	return ports.Decision{}, nil
}

// lab is a factory with past jobs and two versions of its settings. With the old one no job passes, and with
// the new one each does.
type lab struct {
	e        command.Env
	now      *config.Config
	old, new *stage
	remote   string
	out      string
	say      bytes.Buffer
}

func newLab(t *testing.T, jobs int, files map[string]string) *lab {
	t.Helper()
	dir := t.TempDir()
	l := &lab{remote: filepath.Join(dir, "remote"), out: filepath.Join(dir, "out")}
	git := func(when string, args ...string) {
		t.Helper()
		if _, err := patch.Git(t.Context(), l.remote, append(afterwards.Identity(), "GIT_COMMITTER_DATE="+when, "GIT_AUTHOR_DATE="+when), nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(when, readme string) {
		os.WriteFile(filepath.Join(l.remote, "README"), []byte(readme), 0o600)
		git(when, "add", ".")
		git(when, "commit", "-qm", readme)
	}
	os.Mkdir(l.remote, 0o700)
	git("", "init", "-q", "-b", "main")
	for name, text := range files {
		os.MkdirAll(filepath.Join(l.remote, filepath.Dir(name)), 0o700)
		os.WriteFile(filepath.Join(l.remote, name), []byte(text), 0o600)
	}
	commit("2020-01-01T00:00:00Z", "older")
	commit("2021-01-01T00:00:00Z", "base")
	commit("2090-01-01T00:00:00Z", "after the job") // what the job never saw

	settings := func(kind, result string) (*config.Config, *stage) {
		s := &stage{fake: &fake{url: l.remote}, check: func(string) string { return result }}
		name := kind + "-" + t.Name()
		ports.Register("plan", name, func(ports.Env) (ports.Planner, error) { return s, nil })
		ports.Register("sandbox", name, func(ports.Env) (ports.Sandbox, error) { return s, nil })
		ports.Register("model_choice", name, func(ports.Env) (ports.Models, error) { return s, nil })
		ports.Register("tests", name, func(ports.Env) (ports.Check, error) { return s, nil })
		ports.Register("review_agent", name, func(ports.Env) (ports.Check, error) { return s, nil })
		ports.Register("gates", name, func(ports.Env) (ports.Gates, error) { return s, nil })
		ports.Register("request", name, func(ports.Env) (ports.Forge, error) { return s, nil })
		c := &config.Config{Dir: dir, Routes: []config.Route{{}}, Features: map[string]config.Feature{}, Limits: config.Limits{"usd_per_day": 1000}}
		c.Routes[0].To.Repos = []string{"a/b"}
		for _, port := range []string{"plan", "sandbox", "model_choice", "tests", "gates", "request"} {
			c.Features[port] = config.Feature{On: true, Settings: map[string]any{"provider": name}}
		}
		return c, s
	}
	l.e = command.Env{Data: filepath.Join(dir, "data"), Actor: "tester", Role: "operator"}
	l.e.Config, l.old = settings("old", "failed")
	l.now, l.new = settings("new", "passed")
	os.Mkdir(l.e.Data, 0o700)
	for i := range jobs {
		l.past(t, fmt.Sprintf("J-%d", i+1), "a/b")
	}
	return l
}

// past writes a refused job to the log of the factory.
func (l *lab) past(t *testing.T, key string, repos ...string) {
	t.Helper()
	p := contract.Plan{RiskClass: "code", AcceptanceChecks: []contract.Check{{Name: "t", Command: "sh t"}}}
	for _, r := range repos {
		p.Changes = append(p.Changes, contract.Change{Repo: r, Files: []string{"x.txt"}})
	}
	l.log(t, key, "gate.start", map[string]bool{"allow": true})
	l.log(t, key, "plan", map[string]any{"plan": p, "ticket": contract.Ticket{Key: key, Title: "t"}})
	l.log(t, key, "job.refused", map[string]any{"result": map[string]string{"reason": "a check failed"}})
}

func (l *lab) log(t *testing.T, key, action string, detail any) {
	t.Helper()
	log, err := audit.Open(audit.File(l.e.Data))
	if err == nil {
		_, err = log.Append("tester", action, key, detail)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (l *lab) run(t *testing.T, runs int, usd float64, names ...string) error {
	t.Helper()
	b, done, err := newBenchmark(l.e, l.now, "new.yaml", l.out, &l.say)
	if err != nil {
		return err
	}
	defer done()
	return b.run(t.Context(), names, runs, usd, false)
}

// jobs reads one of the two files.
func (l *lab) jobs(t *testing.T, name string) map[string]results.Job {
	t.Helper()
	var in struct{ Jobs []results.Job }
	b, err := os.ReadFile(filepath.Join(l.out, name))
	if err == nil {
		err = json.Unmarshal(b, &in)
	}
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]results.Job{}
	for _, j := range in.Jobs {
		out[j.Key] = j
	}
	return out
}

// The two files are what results compare reads, and nothing of the factory changes on the way.
func TestAReplayFeedsTheComparison(t *testing.T) {
	l := newLab(t, results.Few, nil)
	l.old.usd, l.new.usd = 1, .5
	before, _ := os.ReadFile(audit.File(l.e.Data))
	refs := func() string {
		out, err := patch.Git(t.Context(), l.remote, nil, nil, "for-each-ref")
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	was := refs()
	if err := l.run(t, 2*results.Few, 100); err != nil {
		t.Fatal(err, l.say.String())
	}
	files := []string{filepath.Join(l.out, "old.json"), filepath.Join(l.out, "new.json")}
	out := printed(t, func() error {
		return command.All["results"].Run(t.Context(), command.Env{}, append([]string{"compare"}, files...))
	})
	for _, want := range []string{"old.json: 0 of 20 (0 %) passed, 20.00 US dollars", "new.json: 20 of 20 (100 %) passed, 10.00 US dollars", "\npropose: "} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(l.say.String(), "proofmill results compare '"+files[0]+"' '"+files[1]+"'") || strings.Contains(l.say.String(), "small sample") {
		t.Errorf("the command that compares is missing:\n%s", &l.say)
	}
	for _, s := range []*stage{l.old, l.new} {
		if len(s.runs) != results.Few || s.opens != 0 {
			t.Errorf("%d runs and %d requests", len(s.runs), s.opens)
		}
		for _, saw := range s.saw {
			if saw != "base README" { // neither an older commit nor the one after the job
				t.Fatalf("a writer started from %q", saw)
			}
		}
	}
	if after, _ := os.ReadFile(audit.File(l.e.Data)); !bytes.Equal(before, after) || refs() != was {
		t.Error("the log or the branches of the factory changed")
	}
	if left, _ := os.ReadDir(l.e.Data); len(left) != 1 {
		t.Errorf("the data folder has something new: %v", left)
	}
	if err := l.run(t, 2, 1); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Error("a second replay writes over the first one:", err)
	}
}

func TestAReplayStopsAtItsCaps(t *testing.T) {
	for name, c := range map[string]struct {
		runs       int
		usd, price float64
		change     func(*testing.T, *lab)
		pairs, ran int
		want       []string
	}{
		"runs":             {5, 100, 1, nil, 2, 4, []string{"Replays 2 past jobs", "4 runs, for at most 100.00 US dollars", "small sample: 2 of the 20"}},
		"money, exactly":   {40, 5, 1, nil, 2, 5, []string{"Replays 6 past jobs", "at most 5.00", "Used 5.00", "It stopped early: --max-usd", "2 of 6 jobs"}},
		"money, too much":  {40, 5, 2, nil, 1, 3, []string{"Used 6.00", "It stopped early: --max-usd", "1 of 6 jobs"}},
		"money of the day": {40, 100, 1, func(t *testing.T, l *lab) { l.e.Config.Limits["usd_per_day"] = 3; l.now.Limits["usd_per_day"] = 1 }, 1, 3, []string{"at most 3.00 US dollars, which is what usd_per_day leaves", "1 of 6 jobs"}},
		"money used today": {40, 100, 1, func(t *testing.T, l *lab) {
			l.e.Config.Limits["usd_per_day"] = 5
			l.log(t, "J-1", "usage", audit.Spend{Role: "writer", Usage: contract.Usage{USD: 3, Measured: true}})
		}, 1, 2, []string{"at most 2.00", "1 of 6 jobs"}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, 6, nil)
			l.old.usd, l.new.usd = c.price, c.price
			if c.change != nil {
				c.change(t, l)
			}
			if err := l.run(t, c.runs, c.usd); err != nil {
				t.Fatal(err, l.say.String())
			}
			if n := len(l.old.runs) + len(l.new.runs); n != c.ran {
				t.Errorf("%d writers ran, want %d", n, c.ran)
			}
			if a, b := l.jobs(t, "old.json"), l.jobs(t, "new.json"); len(a) != c.pairs || len(b) != c.pairs {
				t.Errorf("%d and %d jobs in the files, want %d", len(a), len(b), c.pairs)
			}
			for _, want := range c.want {
				if !strings.Contains(l.say.String(), want) {
					t.Errorf("no %q in:\n%s", want, &l.say)
				}
			}
		})
	}
}

// A job that has no verdict with one version is in neither file, or its absence would look like a result.
func TestAReplayWithoutAVerdict(t *testing.T) {
	l := newLab(t, 3, nil)
	l.new.broken = "J-2"
	err := l.run(t, 40, 100, "J-1", "J-2", "J-3")
	if err == nil || !strings.Contains(err.Error(), "1 of 3 jobs gave no verdict") || !strings.Contains(l.say.String(), "J-2 with new.yaml: no verdict") {
		t.Error(err, l.say.String())
	}
	for _, name := range []string{"old.json", "new.json"} {
		if got := l.jobs(t, name); len(got) != 2 || got["J-2"].Key != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}

	// A job that costs more than usd_per_run fails as in the factory, and the others go on.
	l = newLab(t, 2, nil)
	l.new.usd, l.now.Limits["usd_per_run"] = 3, 2
	if err := l.run(t, 40, 100); err != nil {
		t.Fatal(err)
	}
	if got := l.jobs(t, "new.json"); len(got) != 2 || got["J-1"].Outcome != results.Stopped || got["J-1"].USD != 3 {
		t.Errorf("%+v", got)
	}
}

func TestAReplayRefusesBeforeItCosts(t *testing.T) {
	for name, c := range map[string]struct {
		names  []string
		change func(*testing.T, *lab)
		want   string
	}{
		"no such job":     {[]string{"J-1", "J-9"}, nil, "J-9 cannot be replayed"},
		"the same twice":  {[]string{"J-1", "J-1"}, nil, "there twice"},
		"two repos":       {[]string{"J-2"}, func(t *testing.T, l *lab) { l.past(t, "J-2", "a/b", "a/c") }, "changes 2 repos"},
		"no route today":  {[]string{"J-2"}, func(t *testing.T, l *lab) { l.past(t, "J-2", "a/x") }, "no route leads to a/x"},
		"no route in new": {[]string{"J-1"}, func(_ *testing.T, l *lab) { l.now.Routes[0].To.Repos = []string{"a/x"} }, "no route of new.yaml leads to a/b"},
		"nothing left today": {nil, func(t *testing.T, l *lab) {
			l.log(t, "J-1", "usage", audit.Spend{Usage: contract.Usage{USD: 1000, Measured: true}})
		}, "usd_per_day"},
		"stopped by a person": {nil, func(t *testing.T, l *lab) {
			if err := control.Stop(l.e.Data, "somebody", false); err != nil {
				t.Fatal(err)
			}
		}, "nothing to compare"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, 1, nil)
			if c.change != nil {
				c.change(t, l)
			}
			if err := l.run(t, 40, 100, c.names...); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want %q", err, c.want)
			}
			if n := len(l.old.runs) + len(l.new.runs); n != 0 {
				t.Errorf("%d writers ran", n)
			}
		})
	}
	// Without names, a job that cannot be replayed is left out and said.
	l := newLab(t, 1, nil)
	l.past(t, "J-2", "a/b", "a/c")
	if err := l.run(t, 40, 100); err != nil || !strings.Contains(l.say.String(), "J-2 is left out: its plan changes 2 repos") || len(l.jobs(t, "new.json")) != 1 {
		t.Error(err, l.say.String())
	}

	for want, args := range map[string][]string{
		"usage":               {"--with", "x", "--out", "y"},
		"amount in US":        {"--with", "x", "--out", "y", "--max-usd", "NaN"},
		"at least 2":          {"--with", "x", "--out", "y", "--max-usd", "1", "--max-runs", "1"},
		"no such file":        {"--with", filepath.Join(t.TempDir(), "x"), "--out", "y", "--max-usd", "1"},
		"flag provided but n": {"--price", "1"},
	} {
		if err := bench(t.Context(), l.e, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
}

func TestADryReplayRunsNothing(t *testing.T) {
	l := newLab(t, 2, nil)
	l.e.Config.Features["review_agent"] = config.Feature{On: true, Settings: map[string]any{"provider": "old-" + t.Name()}}
	b, done, err := newBenchmark(l.e, l.now, "new.yaml", l.out, &l.say)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if err := b.run(t.Context(), nil, 40, 9, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"4 runs, for at most 9.00 US dollars", "J-1 in a/b from ", "small sample: 2 of the 20", "Careful: new.yaml does not have ", "review_agent (old-", "Nothing ran"} {
		if !strings.Contains(l.say.String(), want) {
			t.Errorf("no %q in:\n%s", want, &l.say)
		}
	}
	if _, err := os.Stat(l.out); err == nil || len(l.old.runs)+len(l.new.runs) != 0 {
		t.Error("it ran, or it left a folder")
	}
}

// Each version works with its own pack and its own checks, and no writer sees a hidden scenario.
func TestAReplayUsesEachVersion(t *testing.T) {
	l := newLab(t, 1, map[string]string{".proofmill/checks.yaml": "name: checks\nscenarios: [secret/case.sh]\n", "secret/case.sh": "exit 0\n"})
	pack := filepath.Join(l.now.Dir, "mine")
	os.MkdirAll(filepath.Join(pack, "prompts"), 0o700)
	os.WriteFile(filepath.Join(pack, "pack.yaml"), []byte("name: mine\n"), 0o600)
	os.WriteFile(filepath.Join(pack, "prompts", "write.md"), []byte("Prefer the short way.\n"), 0o600)
	l.now.Routes[0].Pack = []string{"./mine"}
	l.now.Features["review_agent"] = config.Feature{On: true, Settings: map[string]any{"provider": "strict-" + t.Name()}}
	strict := &stage{fake: &fake{}, check: func(string) string { return "failed" }}
	ports.Register("review_agent", "strict-"+t.Name(), func(ports.Env) (ports.Check, error) { return strict, nil })
	l.now.Features["tests"].Settings["scenarios"] = true
	l.old.check = func(string) string { return "passed" }
	if err := l.run(t, 40, 100); err != nil {
		t.Fatal(err, l.say.String())
	}
	if strings.Contains(l.old.runs[0].Guide, "short way") || !strings.Contains(l.new.runs[0].Guide, "Prefer the short way.") {
		t.Errorf("guides: %q and %q", l.old.runs[0].Guide, l.new.runs[0].Guide)
	}
	if !strings.Contains(l.old.saw[0], "case.sh") || strings.Contains(l.new.saw[0], "case.sh") || !strings.Contains(l.new.runs[0].Guide, "Hidden scenarios") {
		t.Errorf("the writers saw %q and %q", l.old.saw, l.new.saw)
	}
	// The answer still has the scenario, or the change would be refused for taking it away.
	if a, b := l.jobs(t, "old.json")["J-1"], l.jobs(t, "new.json")["J-1"]; a.Outcome != results.Waiting || b.Outcome != results.Stopped || !strings.Contains(b.Reason, `the check "t" failed`) {
		t.Errorf("%+v\n%+v", a, b)
	}
}
