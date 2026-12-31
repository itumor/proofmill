package gates

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	_ "github.com/itumor/proofmill/factory/checks" // it asks the question of the second review
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

const (
	dropped   = "diff --git a/db.go b/db.go\n--- a/db.go\n+++ b/db.go\n@@ -10,2 +10,3 @@ func clean() {\n \ta()\n+\texec(\"DROP TABLE cache\")\n \tb()\n"
	firstSaid = "FIRST-REVIEW-SAID-APPROVE"
)

// door is a forge with one request that a machine can merge.
type door struct {
	guard
	merged []string
}

func (d *door) Merge(_ context.Context, _, id, _ string) error {
	d.merged = append(d.merged, id)
	d.states = []ports.RequestState{{State: "merged"}}
	return nil
}

// judge is a sandbox and a model in one. It keeps what it was given.
type judge struct {
	saw   map[string]string
	runs  int
	usage contract.Usage
	model string
	wait  func(context.Context) error
}

func (j *judge) Ready(context.Context, string) error { return nil }
func (j *judge) Worker(role string) (ports.Worker, error) {
	if role == "writer" {
		return ports.Worker{Model: "acme/small"}, nil
	}
	w := ports.Worker{Image: "i", Command: []string{"c"}}
	if j.model != "" {
		w.Model = "acme/" + j.model
	}
	return w, nil
}
func (j *judge) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	j.runs++
	j.saw = map[string]string{}
	files, err := os.ReadDir(r.Source)
	if err != nil {
		return ports.Outcome{}, err
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(r.Source, f.Name()))
		if err != nil {
			return ports.Outcome{}, err
		}
		j.saw[f.Name()] = string(b)
	}
	rest := r
	rest.Source, rest.Result = "", ""
	b, err := json.Marshal(rest)
	if err != nil {
		return ports.Outcome{}, err
	}
	j.saw["the run"] = string(b)
	if j.wait != nil {
		if err := j.wait(ctx); err != nil {
			return ports.Outcome{}, err
		}
	}
	return ports.Outcome{Usage: j.usage}, os.WriteFile(filepath.Join(r.Result, "second.json"),
		[]byte(`{"verdict":"yes","findings":[],"answers":[{"place":1,"file":"db.go","line":11,"happens":"it drops a cache","harm":false,"can_be_undone":true}]}`), 0o600)
}

// shop is a project that lets a second review decide about deletions, with one request that waits for it.
type shop struct {
	*desk
	conf  *config.Config
	door  *door
	judge *judge
	text  string
}

func newShop(t *testing.T) *shop {
	s := &shop{desk: newDesk(t), judge: &judge{model: "large", usage: contract.Usage{InputTokens: 5, USD: 0.5, Measured: true}}}
	s.text = contract.TextHash("t", "text")
	ports.Register("intake", "shop", func(ports.Env) (ports.Intake, error) { return tells{text: &s.text}, nil })
	ports.Register("sandbox", "shop", func(ports.Env) (ports.Sandbox, error) { return s.judge, nil })
	ports.Register("model_choice", "shop", func(ports.Env) (ports.Models, error) { return s.judge, nil })
	was := Quiet
	Quiet = 0
	t.Cleanup(func() { Quiet = was })
	on := func(settings map[string]any) config.Feature { return config.Feature{On: true, Settings: settings} }
	r := config.Route{Name: "Web shop", Autonomy: "auto_now", WhoDecides: map[string]string{"data_deletion": config.SecondReview}}
	r.To.Repos = []string{"acme/app"}
	fake := map[string]any{"provider": "shop"}
	s.conf = &config.Config{Dir: s.dir, Routes: []config.Route{r}, Models: map[string]config.Model{"writer": {Provider: "acme", Model: "small"}, "reviewer": {Provider: "acme", Model: "large"}},
		Features: map[string]config.Feature{"gates": on(nil), "audit": on(nil), "intake": on(fake), "sandbox": on(fake), "model_choice": on(fake)}}
	s.door = &door{guard: guard{writers: []string{"ann"}, states: []ports.RequestState{{State: "open", Head: "h1", CI: "passed", Base: "main", Checks: []string{"ci"}}}}}
	return s
}

func (s *shop) record(action, job string, detail any) error {
	_, err := s.log.Append("run", action, job, detail)
	return err
}

// deliver runs a job up to its request.
func (s *shop) deliver() {
	s.t.Helper()
	ticket, plan := job("text", "drop the cache", "acme/app")
	plan.RiskClass = "data_deletion"
	ticket.Origin = &contract.Origin{Server: "https://git.example.com", People: []string{"ann"}, Text: s.text, Labeled: labeled}
	g, err := newGates(ports.Env{Config: s.conf, Route: s.conf.Routes[0], Data: filepath.Join(s.dir, s.conf.Folder(0)), Record: s.record})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := g.Approved(s.t.Context(), ticket, plan); err != nil {
		s.t.Fatal(err)
	}
	o := ports.Opened{Job: ticket.Key, Repo: "acme/app", Class: plan.RiskClass, Level: s.conf.Routes[0].Level(plan.RiskClass, s.conf.Protected()), Request: ports.Request{ID: "7", Head: "h1"}, Patch: []byte(dropped),
		Evidence: []contract.Evidence{{Name: "patch", Result: "passed"}, {Name: "unit test", Result: "passed"}, {Name: "review", Result: "passed", Summary: firstSaid, Log: firstSaid}}}
	if err := s.record("plan", ticket.Key, map[string]any{"plan": plan, "ticket": ticket}); err != nil {
		s.t.Fatal(err)
	}
	if _, err := g.Opened(s.t.Context(), o); err != nil {
		s.t.Fatal(err)
	}
	if err := s.record("job.opened", ticket.Key, nil); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shop) look(ctx context.Context) error {
	_, err := Follow(ctx, command.Env{Config: s.conf, Data: s.dir, Actor: "run"}, func(int) (ports.Forge, error) { return s.door, nil }, true)
	return err
}

// held returns why the request waits.
func (s *shop) held() string {
	s.t.Helper()
	recs, err := s.log.Records()
	if err != nil {
		s.t.Fatal(err)
	}
	return autonomy.Replay(recs, false).Units[0].Held
}

func (s *shop) patches() []string {
	s.t.Helper()
	files, err := filepath.Glob(kept(filepath.Join(s.dir, s.conf.Folder(0)), "*"))
	if err != nil {
		s.t.Fatal(err)
	}
	return files
}

func TestSecondReviewQuestion(t *testing.T) {
	s := newShop(t)
	s.deliver()
	if files := s.patches(); len(files) != 1 {
		t.Fatal("the judged patch is not kept:", files)
	} else if info, err := os.Stat(files[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Error("others can read the patch:", info.Mode(), err)
	}
	if err := s.look(t.Context()); err != nil || len(s.door.merged) != 1 || s.judge.runs != 1 {
		t.Fatalf("control: merged %q after %d questions: %v, %s", s.door.merged, s.judge.runs, err, s.held())
	}
	for file, want := range map[string]string{"change.diff": dropped, "places.json": `"line": 11`, "plan.json": "drop the cache", "the run": `"body":"text"`, "PROMPT.md": "places.json"} {
		if !strings.Contains(strings.ToLower(s.judge.saw[file]), strings.ToLower(want)) {
			t.Errorf("%s does not show %q: %s", file, want, s.judge.saw[file])
		}
	}
	for file, text := range s.judge.saw {
		if strings.Contains(text, firstSaid) {
			t.Errorf("%s shows what the first review said", file)
		}
	}
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(recs, func(r audit.Record) bool {
		var d audit.ProjectSpend
		return r.Action == "usage" && json.Unmarshal(r.Detail, &d) == nil && d.Project == "Web shop" && d.Usage.USD == 0.5
	}) {
		t.Error("the review is not booked for its project")
	}
	// The patch goes when its request is merged, but not at once: another run may be about to write its record.
	if len(s.patches()) != 1 {
		t.Error("a new patch is gone")
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(s.patches()[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err := s.look(t.Context()); err != nil || len(s.patches()) != 0 {
		t.Error("the patch of a merged request stays:", s.patches(), err)
	}

	spend := func(s *shop, project string) {
		if err := s.record("usage", "J-9", audit.ProjectSpend{Spend: audit.Spend{Role: "writer", Model: "m", Usage: contract.Usage{USD: 3, Measured: true}}, Project: project}); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		do   func(*shop)
		why  string
		runs int
	}{
		"another patch": {func(s *shop) {
			if err := os.WriteFile(s.patches()[0], []byte(dropped+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "not the one that was judged", 0},
		"no patch": {func(s *shop) {
			if err := os.Remove(s.patches()[0]); err != nil {
				t.Fatal(err)
			}
		}, "the judged patch is gone", 0},
		"no ticket in the log": {func(s *shop) {
			if err := s.record("plan", "acme-app-1", map[string]any{"plan": contract.Plan{Changes: []contract.Change{{}}}}); err != nil {
				t.Fatal(err)
			}
		}, "no ticket", 0},
		"the day is used up": {func(s *shop) { s.conf.Limits = map[string]float64{"usd_per_day": 3}; spend(s, "") }, "usd_per_day", 0},
		"the day of the project is used up": {func(s *shop) {
			s.conf.Limits = map[string]float64{"usd_per_project_day": 3}
			spend(s, "Web shop")
		}, "usd_per_project_day", 0},
		"control: the day of another project": {func(s *shop) {
			s.conf.Limits = map[string]float64{"usd_per_project_day": 3}
			spend(s, "Other")
		}, "", 1},
		"the review itself costs too much": {func(s *shop) { s.conf.Limits = map[string]float64{"usd_per_run": 0.1} }, "usd_per_run", 1},
		"the model of the writer":          {func(s *shop) { s.judge.model = "small" }, "the model of the writer", 0},
		"a model that wrote this change": {func(s *shop) {
			if err := s.record("usage", "acme-app-1", audit.Spend{Role: "writer", Model: "large"}); err != nil {
				t.Fatal(err)
			}
		}, "the model of the writer", 0},
		"a model that nobody knows": {func(s *shop) { s.judge.model = "" }, "nobody can tell which model", 0},

		"a model that failover gives to the writer": {func(s *shop) { s.conf.Further = map[string][]string{"writer": {"large"}} }, "the model of the writer", 0},
		"no sandbox": {func(s *shop) { s.conf.Features["sandbox"] = config.Feature{} }, "sandbox is off", 0},
		"an author from outside, who costs nothing": {func(s *shop) { s.door.writers = nil }, "may not write", 0},
	} {
		s := newShop(t)
		s.deliver()
		c.do(s)
		err := errors.Join(s.look(t.Context()), s.look(t.Context()))
		if s.judge.runs != c.runs || (len(s.door.merged) == 1) != (c.why == "") || !strings.Contains(s.held(), c.why) {
			t.Errorf("%s: merged %q after %d questions, held back because %q, want %q (%v)", name, s.door.merged, s.judge.runs, s.held(), c.why, err)
		}
		if c.runs == 0 && len(s.door.approved) > 0 {
			t.Errorf("%s: the second account approved a commit that no review said yes to", name)
		}
	}

	// A program can choose the models, and then the settings name none.
	for model, want := range map[string]int{"small": 0, "large": 1} {
		s := newShop(t)
		s.conf.Models, s.judge.model = nil, model
		s.deliver()
		s.look(t.Context())
		if s.judge.runs != want || len(s.door.merged) != want {
			t.Errorf("%s: merged %q after %d questions: %s", model, s.door.merged, s.judge.runs, s.held())
		}
	}

	// The time of a look ends in the middle of the review, which goes on. The next look merges.
	s = newShop(t)
	s.deliver()
	ctx, end := context.WithDeadline(t.Context(), time.Now().Add(300*time.Millisecond))
	defer end()
	s.judge.wait = func(inner context.Context) error { <-ctx.Done(); return inner.Err() }
	s.look(ctx)
	if len(s.door.merged) != 0 {
		t.Fatal("merged after the time of the look")
	}
	if err := s.look(t.Context()); err != nil || len(s.door.merged) != 1 || s.judge.runs != 1 {
		t.Errorf("the next look: merged %q after %d questions: %v, %s", s.door.merged, s.judge.runs, err, s.held())
	}

	// The end of the program and an order to stop at once end the review, and then a person decides.
	for name, stop := range map[string]func(*shop, func()){
		"the program ends": func(_ *shop, cancel func()) { cancel() },
		"a stop at once": func(s *shop, _ func()) {
			if err := control.Stop(s.dir, "otto", true); err != nil {
				t.Error(err)
			}
		},
	} {
		s := newShop(t)
		s.deliver()
		ctx, cancel := context.WithCancel(t.Context())
		s.judge.wait = func(inner context.Context) error { stop(s, cancel); <-inner.Done(); return context.Cause(inner) }
		s.look(ctx)
		s.look(t.Context())
		cancel()
		if len(s.door.merged) != 0 || s.judge.runs != 1 || s.held() == "" {
			t.Errorf("%s: merged %q after %d questions: %s", name, s.door.merged, s.judge.runs, s.held())
		}
	}
}

func TestSecondAgain(t *testing.T) {
	s := newShop(t)
	s.deliver()
	if err := s.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	run := func(role string, args ...string) error {
		return command.All["second-again"].Run(t.Context(), command.Env{Config: s.conf, Data: s.dir, Actor: "x", Role: role}, args)
	}
	back := func() bool {
		recs, err := s.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		return autonomy.Replay(recs, false).WentBack(s.conf, s.conf.Routes[0], "data_deletion") != nil
	}
	if err := run("admin", "Web shop", "data_deletion"); err == nil || !strings.Contains(err.Error(), "no merge has given") {
		t.Error("nothing went wrong:", err)
	}
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	if err := autonomy.Revert(recs, s.record, "acme-app-1", false); err != nil || !back() {
		t.Fatal("control: a revert gives the class back to a person:", err)
	}
	for _, role := range []string{"viewer", "approver", "operator"} {
		if err := run(role, "Web shop", "data_deletion"); err == nil || !strings.Contains(err.Error(), "refused: role "+role) || !back() {
			t.Error(role, err)
		}
	}
	for name, args := range map[string][]string{"no class": {"Web shop"}, "another project": {"Other", "data_deletion"}, "a class that is always for a person": {"Web shop", "secrets"},
		"a class that nobody chose": {"Web shop", "network_exposure"}} {
		if err := run("admin", args...); err == nil || !back() {
			t.Error(name, err)
		}
	}
	if err := run("admin", "web shop", "data_deletion"); err != nil || back() {
		t.Error("an admin chose it again:", err)
	}
}
