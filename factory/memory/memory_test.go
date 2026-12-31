package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
)

// fake is every port that a replay needs. It writes one file, and the check says what verdict says.
type fake struct {
	ports.Forge
	url     string
	lessons int // the most that a planner got
	verdict func(lessons int) string
	last    int
	both    *[2]string // results of the acceptance check and of another one
	opens   int
	base    string           // the commit of the last plan
	checks  []contract.Check // of the last plan that was judged
}

func (f *fake) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	f.last, f.lessons, f.base = len(in.Lessons), max(f.lessons, len(in.Lessons)), in.Base
	return contract.Plan{Scope: "x", Changes: []contract.Change{{Repo: in.Repos[0], Files: []string{"x.txt"}}}, RiskClass: "code",
		AcceptanceChecks: []contract.Check{{Name: "t", Command: "sh t"}}, ExpectedResult: "ok"}, contract.Usage{}, nil
}
func (*fake) Ready(context.Context, string) error { return nil }
func (*fake) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	return ports.Outcome{}, errors.Join(os.WriteFile(filepath.Join(r.Result, "README"), []byte("base\n"), 0o600),
		os.WriteFile(filepath.Join(r.Result, "x.txt"), []byte("hello\n"), 0o600))
}
func (*fake) Worker(string) (ports.Worker, error) {
	return ports.Worker{Image: "i", Command: []string{"x"}, Model: "m"}, nil
}
func (f *fake) Check(_ context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	f.checks = in.Plan.AcceptanceChecks
	if f.both != nil {
		return []contract.Evidence{{Name: "t", Result: f.both[0]}, {Name: "other", Result: f.both[1]}}, contract.Usage{}, nil
	}
	if v := f.verdict(f.last); v != "" {
		return []contract.Evidence{{Name: "t", Result: v}}, contract.Usage{}, nil
	}
	return nil, contract.Usage{}, nil
}
func (*fake) Base(context.Context, string) (string, error) { return "main", nil }
func (f *fake) Remote(string) (string, []string, []string) { return f.url, nil, nil }
func (*fake) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}
func (f *fake) Open(context.Context, ports.OpenIn) (ports.Request, error) {
	if f.opens++; f.opens == 1 {
		return ports.Request{}, errors.New("connection reset")
	}
	return ports.Request{URL: "https://forge.example/1"}, nil
}

func fakeDesk(t *testing.T, f *fake) (desk, string) {
	t.Helper()
	dir := t.TempDir()
	f.url = filepath.Join(dir, "remote")
	run := func(args ...string) string {
		t.Helper()
		out, err := patch.Git(t.Context(), f.url, afterwards.Identity(), nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	os.Mkdir(f.url, 0o700)
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(f.url, "README"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-qm", "base")
	name := "fake-" + t.Name()
	ports.Register("plan", name, func(ports.Env) (ports.Planner, error) { return f, nil })
	ports.Register("sandbox", name, func(ports.Env) (ports.Sandbox, error) { return f, nil })
	ports.Register("model_choice", name, func(ports.Env) (ports.Models, error) { return f, nil })
	ports.Register("tests", name, func(ports.Env) (ports.Check, error) { return f, nil })
	c := &config.Config{Routes: []config.Route{{}}, Features: map[string]config.Feature{}}
	for _, port := range []string{"plan", "sandbox", "model_choice", "tests"} {
		c.Features[port] = config.Feature{On: true, Settings: map[string]any{"provider": name}}
	}
	e := ports.Env{Config: c, Data: dir, Record: func(string, string, any) error { return nil }}
	session, err := afterwards.Open(command.Env{Config: c, Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	return desk{Session: session, env: e, forge: f, keep: local{}, store: "team/lessons"}, run("rev-parse", "HEAD")
}

// local judges like the built-in keeper.
type local struct{ builtin }

func lessonFiles(base string, n int) []ports.Lesson {
	var out []ports.Lesson
	for i := range n {
		out = append(out, ports.Lesson{Path: fmt.Sprintf("lessons/a/b/l%02d.md", i), Text: "A short lesson.\n"})
	}
	r, _ := json.Marshal(map[string]any{"repo": "a/b", "base": base, "ticket": contract.Ticket{Key: "J-1", Title: "t"}, "checks": []contract.Check{{Name: "t", Command: "sh t"}}})
	return append(out, ports.Lesson{Path: replayFile(out[n-1].Path), Text: string(r)})
}

func TestNoVerdictIsNoPass(t *testing.T) {
	for _, silent := range []string{"skipped", ""} {
		t.Run("verdict "+silent, func(t *testing.T) {
			// Without the lesson the job fails, with it the check says nothing.
			f := &fake{verdict: func(lessons int) string {
				if lessons == 0 {
					return "failed"
				}
				return silent
			}}
			d, base := fakeDesk(t, f)
			files := lessonFiles(base, 1)
			if out, err := d.judge(t.Context(), "a/b", files[0].Path, files, t.TempDir()); err == nil || out.Decision != "" {
				t.Errorf("judged without a verdict: %+v %v", out, err)
			}
		})
	}
	// Control: a check that passes keeps the lesson.
	f := &fake{verdict: func(lessons int) string { return map[bool]string{true: "passed", false: "failed"}[lessons > 0] }}
	d, base := fakeDesk(t, f)
	files := lessonFiles(base, 1)
	if out, err := d.judge(t.Context(), "a/b", files[0].Path, files, t.TempDir()); err != nil || out.Decision != "keep" {
		t.Errorf("control: %+v %v", out, err)
	}
}

func TestASkippedAcceptanceCheckIsNoPass(t *testing.T) {
	for results, want := range map[[2]string]bool{{"passed", "passed"}: true, {"passed", "skipped"}: true, {"skipped", "passed"}: false, {"passed", "error"}: false} {
		f := &fake{both: &results}
		d, base := fakeDesk(t, f)
		r := replay{Repo: "a/b", Base: base, Ticket: contract.Ticket{Key: "J-1", Title: "t"}, Checks: []contract.Check{{Name: "t", Command: "sh t"}}}
		if why, _, err := d.once(t.Context(), r, nil, t.TempDir(), "tests"); why != "" || (err == nil) != want {
			t.Errorf("%v: %q %v", results, why, err)
		}
	}
}

func TestAReplayUsesNoMoreLessonsThanAJob(t *testing.T) {
	f := &fake{verdict: func(int) string { return "passed" }}
	d, base := fakeDesk(t, f)
	files := lessonFiles(base, 25)
	files = append(files, ports.Lesson{Path: replayFile(files[3].Path), Text: files[25].Text})
	out, err := d.judge(t.Context(), "a/b", files[3].Path, files, t.TempDir())
	if f.lessons != maxLessons {
		t.Errorf("a planner got %d lessons, want %d: %+v %v", f.lessons, maxLessons, out, err)
	}
	// A lesson that no job would get is not judged.
	files[24].Text = strings.Repeat("x", maxText+1)
	if out, err := d.judge(t.Context(), "a/b", files[24].Path, files, t.TempDir()); err == nil || out.Decision != "" {
		t.Errorf("%+v %v", out, err)
	}
}

func TestAReplayOfAnUnknownLesson(t *testing.T) {
	all := []string{"lessons/a/b/x.md", "lessons/a/b/y.md"}
	if got, err := pick(all, "a/b", nil); err != nil || len(got) != 2 {
		t.Error(got, err)
	}
	if got, err := pick(all, "a/b", []string{"y.md"}); err != nil || !slices.Equal(got, all[1:]) {
		t.Error(got, err)
	}
	if got, err := pick(all, "a/b", []string{"z.md"}); err == nil || !strings.Contains(err.Error(), "z.md") || !strings.Contains(err.Error(), "x.md, y.md") {
		t.Error(got, err)
	}
}

func TestProposeAfterAFailedRequest(t *testing.T) {
	f := &fake{}
	d, _ := fakeDesk(t, f)
	c := change{branch: "lesson-x", title: "Lesson", body: "b", write: map[string]string{"lessons/a/b/x.md": "text\n"}}
	if _, _, err := d.request(t.Context(), c); err == nil {
		t.Fatal("the first request should fail")
	}
	branch := func() string {
		out, err := patch.Git(t.Context(), f.url, nil, nil, "for-each-ref", "--format=%(objectname)", "refs/heads/proofmill")
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	before := branch()
	other := maps.Clone(c.write)
	other["lessons/a/b/x.md"] = "another text\n"
	if _, _, err := d.request(t.Context(), change{branch: c.branch, title: c.title, body: c.body, write: other}); err == nil || !strings.Contains(err.Error(), "other content") {
		t.Error("a branch with other content is used:", err)
	}
	if url, _, err := d.request(t.Context(), c); err != nil || url == "" {
		t.Error("the retry fails:", err)
	}
	if before == "" || branch() != before {
		t.Error("the branch moved")
	}

	// The same change on top of a commit of somebody else is not ours.
	run := func(args ...string) {
		t.Helper()
		if _, err := patch.Git(t.Context(), f.url, afterwards.Identity(), nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("checkout", "-qb", "proofmill/lesson-y")
	run("commit", "-q", "--allow-empty", "-m", "foreign")
	os.WriteFile(filepath.Join(f.url, "foreign"), []byte("x\n"), 0o600)
	run("add", ".")
	run("commit", "-qm", "foreign file")
	os.MkdirAll(filepath.Join(f.url, "lessons/a/b"), 0o700)
	os.WriteFile(filepath.Join(f.url, "lessons/a/b/x.md"), []byte("text\n"), 0o644)
	run("add", ".")
	run("commit", "-qm", "the lesson")
	run("checkout", "-q", "main")
	c.branch = "lesson-y"
	if _, _, err := d.request(t.Context(), c); err == nil || !strings.Contains(err.Error(), "other content") {
		t.Error("a branch with a foreign commit is used:", err)
	}
}

func TestLessonsStayWithTheirRepo(t *testing.T) {
	f := &fake{}
	fakeDesk(t, f)
	for _, dir := range []string{"a/b", "a/c", "a/b/nested"} {
		p := filepath.Join(f.url, "lessons", dir)
		os.MkdirAll(p, 0o700)
		os.WriteFile(filepath.Join(p, "x.md"), []byte(dir+"\n"), 0o600)
	}
	os.Symlink("c", filepath.Join(f.url, "lessons/a/link"))
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "l"}} {
		if _, err := patch.Git(t.Context(), f.url, afterwards.Identity(), nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	for repo, want := range map[string]string{"a/b": "a/b\n", "a/c": "a/c\n", "a/*": "", "a/?": "", "a/link": "", "a": "", "../a/b": "", "a/b/../c": "", "/a/b": ""} {
		files, _, _ := read(t.Context(), f, "team/lessons", repo, t.TempDir())
		var got string
		for _, x := range files {
			got += x.Text
		}
		if got != want {
			t.Errorf("%s reads %q, want %q", repo, got, want)
		}
	}
}

// The people who read a lesson see its text on the forge. What they cannot see must not reach a planner.
func TestHiddenTextIsNoLesson(t *testing.T) {
	for name, text := range map[string]string{"zero width": "use the\u200b star", "right to left": "use \u202ethe star", "tag characters": "use the star\U000e0041\U000e0042",
		"bell": "use\a the star", "carriage return": "good\rbad", "variation selector": "use the star\U000e0101"} {
		if problem(text, nil) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, text := range map[string]string{"plain": "Use the *star*.\n\n\t- not the plus\n", "from Windows": "one\r\ntwo\r\n", "other scripts": "größer, 乘法, ضرب\n", "a sign with colour": "\u26a0\ufe0f slow\n"} {
		if why := problem(text, nil); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
}

func TestEveryJobCanProposeALesson(t *testing.T) {
	seen := map[string]bool{}
	for _, job := range []string{"T-1", "factory-shop-1", "webhook_deploy_7", "MY_PROJ-12", "a.b-1"} {
		for _, repo := range []string{"a/b", "a/c"} {
			name, _, err := builtin{}.Propose(t.Context(), repo, job, "the same text")
			if err == nil {
				err = validPath(repo, name)
			}
			if err != nil {
				t.Errorf("%s: %v", job, err)
			}
			// The branch takes only the last part of the path, and two repos must not meet in it.
			if b := branchOf("lesson", name); seen[b] {
				t.Errorf("%s in %s: branch %s is taken", job, repo, b)
			} else {
				seen[b] = true
			}
		}
	}
}

// answered is a forge on which a person has answered the request already.
type answered struct {
	*fake
	state string
}

func (a answered) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{ID: "3", URL: "https://forge.example/3"}, nil
}
func (a answered) Landed(context.Context, string, string) (ports.Landing, error) {
	return ports.Landing{State: a.state}, nil
}

func TestAnAnsweredRequestIsNotNew(t *testing.T) {
	d, _ := fakeDesk(t, &fake{})
	for state, want := range map[string]string{"open": "", "closed": "closed", "merged": "merged"} {
		d.forge = answered{&fake{}, state}
		url, got, err := d.request(t.Context(), change{branch: "lesson-x"})
		if err != nil || url != "https://forge.example/3" || got != want {
			t.Errorf("%s: %q %q %v", state, url, got, err)
		}
	}
}

// A job over two repos has checks for each. The replay has one of them, so the check of the other
// one cannot pass in it.
func TestAReplayUsesTheChecksOfItsRepo(t *testing.T) {
	f := &fake{verdict: func(lessons int) string { return map[bool]string{true: "passed", false: "failed"}[lessons > 0] }}
	d, base := fakeDesk(t, f)
	files := lessonFiles(base, 1)
	r, _ := json.Marshal(replay{Repo: "a/b", Base: base, Ticket: contract.Ticket{Key: "J-1", Title: "t"},
		Checks: []contract.Check{{Name: "t", Command: "sh t", Repo: "a/b"}, {Name: "far", Command: "sh far", Repo: "a/c"}}})
	files[1].Text = string(r)
	if out, err := d.judge(t.Context(), "a/b", files[0].Path, files, t.TempDir()); err != nil || out.Decision != "keep" {
		t.Errorf("%+v %v", out, err)
	}
	if len(f.checks) != 1 || f.checks[0].Name != "t" {
		t.Errorf("checks of the replay: %+v", f.checks)
	}
}

func TestALessonBeyondTheLimitIsNotJudged(t *testing.T) {
	f := &fake{verdict: func(int) string { return "passed" }}
	d, base := fakeDesk(t, f)
	files := lessonFiles(base, maxLessons+1)
	if out, err := d.judge(t.Context(), "a/b", files[maxLessons].Path, files, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than 20 lessons") {
		t.Errorf("%+v %v", out, err)
	}
}

func TestTheSizeOfALesson(t *testing.T) {
	if got := problem(strings.Repeat("a", 4<<10), nil); got != "" {
		t.Error("4 KiB:", got)
	}
	if got := problem(strings.Repeat("a", 4<<10+1), nil); got != "it has more than 4096 bytes" {
		t.Errorf("one byte more: %q", got)
	}
}

// The default branch holds the solution of a job that was merged, so a planner that reads it finds nothing to do.
func TestAReplayPlansOnTheCommitOfTheJob(t *testing.T) {
	f := &fake{verdict: func(int) string { return "passed" }}
	d, base := fakeDesk(t, f)
	r := replay{Repo: "a/b", Base: base, Ticket: contract.Ticket{Key: "J-1", Title: "t"}, Checks: []contract.Check{{Name: "t", Command: "sh t"}}}
	if why, _, err := d.once(t.Context(), r, nil, t.TempDir(), "tests"); why != "" || err != nil {
		t.Fatal(why, err)
	}
	if f.base != base {
		t.Errorf("the planner got the commit %q, want %s", f.base, base)
	}
}
