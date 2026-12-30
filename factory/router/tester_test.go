package router

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

const (
	wish  = "The file x holds the word two."
	other = "It is a normal file."
	// probeMark stands in the file and in the command of each test of the tester, and nowhere else.
	probeMark = "HIDDEN-PROBE"
)

// exam is a plant whose model for the role tester follows a script. Its sandbox really runs the commands.
type exam struct {
	*plant
	answers []string // what the tester writes, one for each question; the last one repeats
	body    string   // of the ticket
	same    bool     // the tester has the model of the writer

	asked  []string // each run of the tester with all that it can see, as text
	wrote  []string // the same for the writer
	guides []string
	ran    int // commands
	bodies []string
	seen   [][]contract.Evidence // what the gate got
}

type examIntake struct{ *exam }

func (e examIntake) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, plan, err := e.plant.Ticket(ctx, i)
	t.Body = e.body
	return t, plan, err
}

type examModels struct{ *exam }

func (e examModels) Worker(role string) (ports.Worker, error) {
	if role == "tester" && !e.same {
		return ports.Worker{Image: "i", Model: "m/tester"}, nil
	}
	return ports.Worker{Image: "i", Model: "m/writer"}, nil
}

type examForge struct{ *exam }

func (e examForge) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	e.bodies = append(e.bodies, in.Body)
	return e.plant.Open(ctx, in)
}

type examGates struct {
	yes
	*exam
}

func (e examGates) Authorize(r ports.AuthRequest) ports.Decision { return e.yes.Authorize(r) }
func (e examGates) Approved(ctx context.Context, t contract.Ticket, p contract.Plan) (ports.Decision, error) {
	return e.yes.Approved(ctx, t, p)
}
func (e examGates) Opened(_ context.Context, o ports.Opened) (ports.Decision, error) {
	e.seen = append(e.seen, o.Evidence)
	return ports.Decision{}, nil
}

type examBox struct {
	ports.Sandbox
	*exam
}

// all is everything that a worker gets, as text.
func all(r ports.Run) string {
	raw, _ := json.Marshal(r)
	text := string(raw)
	filepath.WalkDir(r.Source, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && d.Name() == ".git" {
			return errors.Join(err, fs.SkipDir)
		}
		rel, _ := filepath.Rel(r.Source, name)
		text += "\nfile " + rel
		if !d.IsDir() {
			b, _ := os.ReadFile(name)
			text += "\n" + string(b)
		}
		return nil
	})
	return text
}

func (e examBox) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	switch r.Role {
	case "tester":
		e.asked = append(e.asked, all(r))
		return ports.Outcome{Usage: contract.Usage{Measured: true}},
			os.WriteFile(filepath.Join(r.Result, "tests.json"), []byte(pick(e.answers, len(e.asked)-1)), 0o600)
	case "writer":
		e.wrote, e.guides = append(e.wrote, all(r)), append(e.guides, r.Guide)
		return builder{plant: e.plant}.Run(ctx, r)
	}
	e.ran++
	return really(ctx, r)
}

// really runs the command of r in its files, with the wrapper and all.
func really(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	c := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return ports.Outcome{ExitCode: exit.ExitCode(), Log: string(out)}, nil
	}
	return ports.Outcome{Log: string(out)}, err
}

// tests is an answer of the tester. Each test is a sentence and a shell script.
func tests(t *testing.T, pairs ...string) string {
	t.Helper()
	list := []probe{}
	for i := 0; i < len(pairs); i += 2 {
		list = append(list, probe{Repo: "a/app", Sentence: pairs[i], File: "probes/" + probeMark + ".sh",
			Content: "# " + probeMark + "\n" + pairs[i+1] + "\n", Command: "sh probes/" + probeMark + ".sh"})
	}
	raw, err := json.Marshal(map[string]any{"tests": list})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// begin sets the role on or off, and leaves the setting out when on is nil.
func (e *exam) begin(t *testing.T, on any) *exam {
	t.Helper()
	if e.plant == nil {
		e.plant = &plant{}
	}
	if e.body == "" {
		e.body = "Please.\n\n- " + wish + "\n- " + other + "\n"
	}
	e.start(t)
	settings := map[string]any{}
	if on != nil {
		settings["tester"] = on
	}
	e.cfg.Features["model_choice"] = config.Feature{On: true, Settings: settings}
	return e
}

func (e *exam) do(ctx context.Context, t *testing.T) Result {
	t.Helper()
	r := e.router(t)
	r.Intake, r.models, r.forge, r.gates = examIntake{e}, examModels{e}, examForge{e}, examGates{exam: e}
	r.sandbox, r.writer, r.guide = examBox{exam: e}, examBox{exam: e}, "the packs"
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

// said is the evidence of the tests from the ticket: names and results.
func said(list []contract.Evidence) (out []string) {
	for _, e := range list {
		if strings.HasPrefix(e.Name, "ticket test ") {
			out = append(out, e.Name+" "+e.Result)
		}
	}
	return out
}

func (e *exam) actions(t *testing.T) (out []string, text string) {
	t.Helper()
	records, err := e.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		out = append(out, r.Action)
		text += r.Action + " " + string(r.Detail) + "\n"
	}
	return out, text
}

func TestTheWriterSeesNoTestOfTheTester(t *testing.T) {
	e := &exam{plant: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 3}}},
		body: wish + "\n\nproofmill-plan:\n  scope: PLAN-OF-A-PERSON\n\nThe end."}
	e.answers = []string{tests(t, wish, "grep -q two x")}
	e.begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" {
		t.Fatal(got)
	}
	if len(e.wrote) != 2 || len(e.asked) != 1 {
		t.Fatalf("%d runs of the writer, %d of the tester", len(e.wrote), len(e.asked))
	}
	for i, all := range e.wrote {
		if strings.Contains(all, probeMark) || strings.Contains(all, "grep -q two") {
			t.Errorf("run %d of the writer sees the test:\n%s", i+1, all)
		}
		if e.guides[i] != "the packs"+testerGuide {
			t.Errorf("run %d of the writer has the guide %q", i+1, e.guides[i])
		}
	}
	// The tester sees the ticket and the repo before the change.
	for _, want := range []string{wish, "The end.", "file repos/a/app/.gitea/workflows/ci.yml"} {
		if !strings.Contains(e.asked[0], want) {
			t.Errorf("the tester does not see %q", want)
		}
	}
	for _, never := range []string{"PLAN-OF-A-PERSON", "test -s x", "the packs", "file repos/a/app/x", "log of the CI"} {
		if strings.Contains(e.asked[0], never) {
			t.Errorf("the tester sees %q", never)
		}
	}
	// It ran again after the repair for the CI, and the gate gets the last answer only.
	if len(e.seen) != 1 || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 passed"}) {
		t.Errorf("the gate got %+v", e.seen)
	}
	if !strings.Contains(e.bodies[0], "ticket test 1: failed") {
		t.Errorf("the first change does not fulfil the ticket, and the request says:\n%s", e.bodies[0])
	}
	files, err := exec.Command("git", "-C", e.repo, "log", "--all", "-p").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(files))
	}
	_, log := e.actions(t)
	for place, text := range map[string]string{"repo": string(files), "log": log, "request": e.bodies[0]} {
		if strings.Contains(text, probeMark) {
			t.Errorf("the %s holds the test", place)
		}
	}
}

func TestATestThatPassesBeforeTheChangeIsLeftOut(t *testing.T) {
	e := (&exam{answers: []string{tests(t, other, "test -d .gitea", wish, "grep -q new x")}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" {
		t.Fatal(got)
	}
	if got := said(e.seen[0]); !slices.Equal(got, []string{"ticket test 1 passed"}) {
		t.Error(got)
	}
	if strings.Contains(e.bodies[0], other) || !strings.Contains(e.bodies[0], wish) {
		t.Error(e.bodies[0])
	}
	if _, log := e.actions(t); !strings.Contains(log, `"left_out":1`) || !strings.Contains(log, `"written":2`) {
		t.Error(log)
	}

	e = (&exam{answers: []string{tests(t, other, "test -d .gitea")}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || said(e.seen[0]) != nil || e.ran != 1 {
		t.Error("the only test proves nothing:", got, e.seen, e.ran)
	}
	if e.guides[0] != "the packs" {
		t.Errorf("no test is left, and the writer hears %q", e.guides[0])
	}
}

func TestAFailedTestOfTheTesterIsInTheRequest(t *testing.T) {
	e := (&exam{answers: []string{tests(t, wish, "echo "+probeMark+"; grep two x", other, "test -f x")}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || got.Reason != "" {
		t.Fatal(got)
	}
	if want := "ticket test 1: failed (this sentence of the ticket is not fulfilled, or its test is wrong, so a person has to decide: \"" + wish + "\")"; !strings.Contains(e.bodies[0], want) {
		t.Errorf("the request does not say %q:\n%s", want, e.bodies[0])
	}
	if strings.Contains(e.bodies[0], probeMark) {
		t.Error("the request shows the test:\n", e.bodies[0])
	}
	if got := said(e.seen[0]); !slices.Equal(got, []string{"ticket test 1 failed", "ticket test 2 passed"}) {
		t.Error("the gate got", got)
	}
	if len(e.wrote) != 1 || len(e.tries(t)) != 0 {
		t.Errorf("a failed test started a repair: %d runs of the writer", len(e.wrote))
	}
}

func TestWithoutTheTesterNothingChanges(t *testing.T) {
	var first []string
	for name, on := range map[string]any{"not set": nil, "false": false} {
		e := (&exam{answers: []string{tests(t, wish, "false")}}).begin(t, on)
		if got := e.do(t.Context(), t); got.State != "opened" {
			t.Fatal(name, got)
		}
		if len(e.asked) != 0 || e.ran != 0 || len(e.wrote) != 1 || e.guides[0] != "the packs" {
			t.Errorf("%s: %d runs of the tester, %d of a test, guide %q", name, len(e.asked), e.ran, e.guides)
		}
		if said(e.seen[0]) != nil || strings.Contains(e.bodies[0], "ticket test") {
			t.Errorf("%s: %s", name, e.bodies[0])
		}
		actions, log := e.actions(t)
		if strings.Contains(log, "tester") && name == "not set" || slices.Contains(actions, "tester") || slices.Contains(actions, "tester.result") {
			t.Errorf("%s: the log names the tester: %q", name, actions)
		}
		if first == nil {
			first = actions
		} else if !slices.Equal(first, actions) {
			t.Errorf("%q and %q", first, actions)
		}
		kept, err := e.router(t).ledger.Delivered()
		if err != nil || len(kept) != 1 {
			t.Fatal(kept, err)
		}
		if raw, err := os.ReadFile(kept[0]); err != nil || strings.Contains(string(raw), `"Tests"`) {
			t.Errorf("%s: %v %s", name, err, raw)
		}
	}
}

// A later run repairs the change without the memory of the first one.
func TestALaterRunStillHasTheTests(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	e := &exam{plant: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}, then: stop, cfg: &config.Config{Limits: config.Limits{"repair_rounds": 3}}}}
	e.answers = []string{tests(t, wish, "grep -q two x")}
	e.begin(t, true)
	if got := e.do(ctx, t); got.State != "failed" {
		t.Fatal(got)
	}
	e.then = nil
	if got := e.do(t.Context(), t); got.State != "opened" {
		t.Fatal(got)
	}
	if len(e.asked) != 1 || len(e.wrote) != 2 || strings.Contains(e.wrote[1], probeMark) {
		t.Errorf("%d runs of the tester, %d of the writer", len(e.asked), len(e.wrote))
	}
	if len(e.seen) != 1 || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 passed"}) {
		t.Errorf("the gate got %+v", e.seen)
	}
}

func TestATestThatSaysNothingIsSkipped(t *testing.T) {
	for name, c := range map[string]struct{ script, file, want string }{
		"a command that is missing": {"no-such-command-here", "", "ticket test 1 skipped"},
		"a file in its place":       {"false", "x", "ticket test 1 skipped"},
	} {
		answer := tests(t, wish, c.script)
		if c.file != "" {
			answer = strings.Replace(answer, `"probes/`+probeMark+`.sh"`, `"`+c.file+`"`, 1)
			answer = strings.Replace(answer, "sh probes/"+probeMark+".sh", "sh "+c.file, 1)
		}
		e := (&exam{answers: []string{answer}}).begin(t, true)
		if got := e.do(t.Context(), t); got.State != "opened" || !slices.Equal(said(e.seen[0]), []string{c.want}) {
			t.Error(name, got, e.seen)
		}
	}
}

func TestTheTesterMayAnswerOnceMore(t *testing.T) {
	good := tests(t, wish, "grep -q new x")
	for name, bad := range map[string]string{
		"no list":             `{}`,
		"another sentence":    tests(t, "Something else.", "false"),
		"no sentence":         tests(t, "", "false"),
		"six tests":           tests(t, wish, "", wish, "", wish, "", wish, "", wish, "", wish, ""),
		"another repo":        strings.Replace(good, "a/app", "a/other", 1),
		"outside the repo":    strings.Replace(good, `"probes/`, `"../probes/`, 1),
		"in the folder .git":  strings.Replace(good, `"probes/`, `"sub/.GIT/`, 1),
		"without a command":   strings.Replace(good, `"sh probes/`+probeMark+`.sh"`, `" "`, 1),
		"an unknown field":    strings.Replace(good, `"repo"`, `"why":"x","repo"`, 1),
		"without a file name": strings.Replace(good, `"probes/`+probeMark+`.sh"`, `"."`, 1),
	} {
		e := (&exam{answers: []string{bad, good}}).begin(t, true)
		if got := e.do(t.Context(), t); got.State != "opened" || len(e.asked) != 2 || !slices.Equal(said(e.seen[0]), []string{"ticket test 1 passed"}) {
			t.Errorf("%s: %+v, %d questions, %+v", name, got, len(e.asked), e.seen)
		}
	}
	e := (&exam{answers: []string{`{"tests": []}`}}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "opened" || len(e.asked) != 1 || e.ran != 0 {
		t.Error("no test is a valid answer:", got)
	}
}

func TestTheTesterIsNotTheWriter(t *testing.T) {
	e := (&exam{same: true}).begin(t, true)
	if got := e.do(t.Context(), t); got.State != "failed" || !strings.Contains(got.Reason, "same model as the writer: m/writer") || len(e.wrote) != 0 {
		t.Error(got)
	}
}

func TestATestStaysInItsTree(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := errors.Join(os.Symlink(outside, filepath.Join(dir, "out")), os.WriteFile(filepath.Join(dir, "plain"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]bool{"a/b/c": true, "plain": false, "plain/x": false, "out": false, "out/x": false} {
		if fits, _ := put(dir, probe{File: file, Content: "c"}); fits != want {
			t.Errorf("%s: %v", file, fits)
		}
	}
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Error(left, err)
	}
}

func TestWithoutPlan(t *testing.T) {
	for in, want := range map[string]string{
		"a\nb": "a\nb",
		"a\nproofmill-plan:\n  scope: s\n\n# c\n\tx\nb": "a\nb",
		"proofmill-plan:\r\n  scope: s\r\n":             "",
	} {
		if got := withoutPlan(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// examShop is the shop of two repos with a tester. The writer gets everything else.
type examShop struct {
	shop
	answer string
	source string // what the tester sees
}

func (s *examShop) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Role == "" && slices.Contains(r.Command, probeWrap) {
		return really(ctx, r)
	} else if r.Role != "tester" {
		return s.shop.Run(ctx, r)
	}
	s.source = all(r)
	return ports.Outcome{Usage: contract.Usage{Measured: true}}, os.WriteFile(filepath.Join(r.Result, "tests.json"), []byte(s.answer), 0o600)
}

type examPair struct{ *twins }

func (examPair) Worker(role string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Model: "m/" + role}, nil
}

// Each repo has its own tests, and none of them refuses a change that all repos passed together.
func TestTheTesterWithReposTogether(t *testing.T) {
	w := &twins{dir: t.TempDir(), web: "two\n"}
	for _, repo := range []string{"app", "web"} {
		src := filepath.Join(w.dir, repo)
		if err := errors.Join(os.Mkdir(src, 0o700), os.WriteFile(filepath.Join(src, "api"), []byte("one "+repo+"\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q", "-b", "main", src}, {"-C", src, "add", "-A"},
			{"-C", src, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "-m", "one"}, {"clone", "-q", "--bare", src, src + ".git"}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
		}
	}
	log, err := audit.Open(filepath.Join(w.dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	book, err := ledger.Open(filepath.Join(w.dir, "route"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Limits: config.Limits{"repair_rounds": 0}, Features: map[string]config.Feature{"request": {On: true},
		"model_choice": {On: true, Settings: map[string]any{"tester": true}}, "tests": {On: true, Settings: map[string]any{"together": true}}}}
	raw, err := json.Marshal(map[string]any{"tests": []probe{
		{Repo: "team/web", Sentence: "one", File: "t1", Content: "c", Command: "grep three api"},
		{Repo: "team/app", Sentence: "one", File: "t2", Content: "c", Command: "grep two api"}}})
	if err != nil {
		t.Fatal(err)
	}
	box := &examShop{shop: shop{w: w}, answer: string(raw)}
	r := &Router{cfg: cfg, log: log, actor: "test", Intake: w, gates: yes{}, forge: w, ledger: book, models: examPair{w}, sandbox: box, writer: box, data: w.dir,
		planner: given{contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r",
			Changes: []contract.Change{{Repo: "team/web", Files: []string{"api"}}, {Repo: "team/app", Files: []string{"api"}}},
			AcceptanceChecks: []contract.Check{{Name: "app", Command: "grep two api", Repo: "team/app"},
				{Name: "fits", Command: "cmp api ../app/api", Repo: "team/web"}}}}}
	r.route.To.Repos, r.route.To.Order = []string{"team/web", "team/app"}, []string{"team/app", "team/web"}
	if r.tests, err = ports.Get[ports.Check](ports.Env{Config: cfg, Route: r.route}, "tests"); err != nil {
		t.Fatal(err)
	}
	r.checks = r.tests
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if got := r.Results()[0]; got.State != "opened" || len(w.opened) != 2 {
		t.Fatal(got)
	}
	for i, want := range []string{"ticket test 2 passed", "ticket test 1 failed"} { // app comes first
		if got := said(w.opened[i].Evidence); !slices.Equal(got, []string{want}) {
			t.Errorf("%s has %q, want %q", w.opened[i].Repo, got, want)
		}
	}
	if !strings.Contains(box.source, "one app") || !strings.Contains(box.source, "one web") {
		t.Error("the tester does not see both repos:", box.source)
	}
}
