package router

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/packs"
)

// planted is a token of a service that does not exist. Only the stand-in for gitleaks knows its form. It is put
// together here, so that this file holds none itself.
var planted = "madeup" + "-" + strings.Repeat("c4", 12)

var plantedForm = regexp.MustCompile(`madeup-[0-9a-f]+`)

func init() { outgoing.Stand = &stand{} }

// stand takes the place of gitleaks and its sandbox, because these tests have no Docker. It reads the folder that a
// real one gets, and leaves the same reports, with the value in them.
type stand struct {
	ports.Sandbox
	ready error
	blind func() bool // it finds nothing as long as this is true
	fail  error       // of a run
	mu    sync.Mutex
	runs  []ports.Run
}

func (s *stand) Ready(context.Context, string) error { return s.ready }

func (s *stand) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	s.mu.Lock()
	s.runs = append(s.runs, r)
	s.mu.Unlock()
	if s.fail != nil {
		return ports.Outcome{}, s.fail
	}
	type hit struct {
		RuleID, File, Commit, Secret string
		StartLine                    int
	}
	reports := map[string][]hit{}
	look := func(report, file, commit string, line int, text string) {
		if v := plantedForm.FindString(text); v != "" && (s.blind == nil || !s.blind()) {
			reports[report] = append(reports[report], hit{"made-up-token", file, commit, v, line})
		}
	}
	scan := filepath.Join(r.Source, "scan")
	dirs, err := os.ReadDir(scan)
	if err != nil {
		return ports.Outcome{}, err
	}
	for _, d := range dirs {
		root := filepath.Join(scan, d.Name())
		reports[d.Name()] = []hit{}
		if err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			name, _ := filepath.Rel(root, path)
			for i, l := range strings.Split(string(raw), "\n") {
				look(d.Name(), name, "", i+1, l)
			}
			return err
		}); err != nil {
			return ports.Outcome{}, err
		}
	}
	if git := filepath.Join(r.Source, "history.git"); dirThere(git) {
		out, err := exec.CommandContext(ctx, "git", "--git-dir="+git, "log", "-p", "--all", "--no-renames", "--format=commit %H").Output()
		if err != nil {
			return ports.Outcome{}, err
		}
		reports["history"] = []hit{}
		var commit, file string
		for _, l := range strings.Split(string(out), "\n") {
			if c, ok := strings.CutPrefix(l, "commit "); ok {
				commit = c
			} else if f, ok := strings.CutPrefix(l, "+++ b/"); ok {
				file = f
			} else if strings.HasPrefix(l, "+") {
				look("history", file, commit, 1, l)
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(r.Result, "out"), 0o700); err != nil {
		return ports.Outcome{}, err
	}
	for name, hits := range reports {
		raw, err := json.Marshal(hits)
		if err := errors.Join(err, os.WriteFile(filepath.Join(r.Result, "out", name+".json"), raw, 0o600)); err != nil {
			return ports.Outcome{}, err
		}
	}
	return ports.Outcome{}, nil
}

func dirThere(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// scanner puts s in the place of gitleaks for one test, which must not run beside others.
func scanner(t *testing.T, s *stand) *stand {
	t.Helper()
	was := outgoing.Stand
	outgoing.Stand = s
	t.Cleanup(func() { outgoing.Stand = was })
	return s
}

// holds says whether a git folder has any object with the token, also one that no branch names.
func holds(t *testing.T, dir string) bool {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "cat-file", "--batch-all-objects", "--batch").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(out), planted)
}

// headed is a plant whose ticket has another title and text.
type headed struct {
	*plant
	title, body string
}

func (d headed) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, given, err := d.plant.Ticket(ctx, i)
	t.Title, t.Body = d.title, d.body
	return t, given, err
}

// clean wants that nothing of the token is at the forge or in anything that the job left.
func (p *plant) clean(t *testing.T, r Result) {
	t.Helper()
	if holds(t, p.repo) {
		t.Error("the forge has an object with the token")
	}
	if strings.Contains(r.Reason+strings.Join(p.fed, "")+p.everything(t), planted) {
		t.Error("the value is shown")
	}
}

const foundInX = "rule made-up-token in x, line 1"

// The writer reads the rule and the place, and tries again.
func TestFirstPushIsScanned(t *testing.T) {
	p := &plant{writes: []string{planted + "\n", "new\n"}}
	p.start(t)
	r := p.run(t.Context(), t)
	if r.State != "opened" || len(p.fed) != 2 || !strings.Contains(p.fed[1], foundInX) || !strings.Contains(p.fed[1], "Take the secret out") {
		t.Errorf("%s: %s, feedback %q", r.State, r.Reason, p.fed)
	}
	p.clean(t, r)

	// It never takes the token out.
	p = &plant{writes: []string{planted + "\n"}}
	p.start(t)
	if r = p.run(t.Context(), t); r.State != "refused" || !strings.Contains(r.Reason, foundInX) || p.open.calls != 0 || p.arrived() {
		t.Errorf("%s: %s, %d requests", r.State, r.Reason, p.open.calls)
	}
	p.clean(t, r)

	// The push looks once more by itself, and what it finds is thrown away.
	p = &plant{writes: []string{planted + "\n"}}
	p.start(t)
	scanner(t, &stand{blind: func() bool { return p.check.calls == 0 }})
	if r = p.run(t.Context(), t); r.State != "refused" || !strings.Contains(r.Reason, foundInX+", commit ") || p.open.calls != 0 || p.arrived() {
		t.Errorf("at the push: %s: %s, %d requests", r.State, r.Reason, p.open.calls)
	}
	p.clean(t, r)
	if dirThere(p.router(t).ledger.Outbox("T-1")) {
		t.Error("the finished work with the token is still there")
	}
}

func TestRepairPushIsScanned(t *testing.T) {
	p := &plant{writes: []string{"new\n", planted + "\n", "repaired\n"}, ci: []string{"failed", "passed"}}
	p.start(t)
	r := p.run(t.Context(), t)
	if r.State != "opened" || len(p.fed) != 3 || !strings.Contains(p.fed[2], foundInX) || p.file(t, "x") != "repaired" {
		t.Errorf("%s: %s, feedback %q", r.State, r.Reason, p.fed)
	}
	p.clean(t, r)

	p = &plant{writes: []string{"new\n", planted + "\n"}, ci: []string{"failed", "passed"}}
	p.start(t)
	scanner(t, &stand{blind: func() bool { return p.check.calls < 2 }})
	if r = p.run(t.Context(), t); !r.Bad() || !strings.Contains(r.Reason, foundInX+", commit ") || p.file(t, "x") != "new" {
		t.Errorf("at the push: %s: %s", r.State, r.Reason)
	}
	p.clean(t, r)
}

func TestConflictPushIsScanned(t *testing.T) {
	const both = "ours\ntheirs\n"
	p := clashing(t, &plant{writes: []string{"ours\n", both + planted + "\n", both}})
	r := p.run(t.Context(), t)
	if r.State != "opened" || len(p.fed) != 3 || !strings.Contains(p.fed[2], "rule made-up-token in x, line 3") || p.file(t, "x")+"\n" != both {
		t.Errorf("%s: %s, feedback %q", r.State, r.Reason, p.fed)
	}
	p.clean(t, r)

	p = &plant{writes: []string{"ours\n", both + planted + "\n"}}
	clashing(t, p)
	scanner(t, &stand{blind: func() bool { return p.check.calls < 2 }})
	if r = p.run(t.Context(), t); !r.Bad() || !strings.Contains(r.Reason, "rule made-up-token in x, line 3, commit ") || p.file(t, "x") != "ours" {
		t.Errorf("at the push: %s: %s", r.State, r.Reason)
	}
	p.clean(t, r)
}

// The finished work holds a commit that added the token, and one after it that took it out again.
func TestOlderCommitWithAFindingIsNeverPushed(t *testing.T) {
	p := &plant{}
	p.start(t)
	src := filepath.Join(p.dir, "src")
	first := p.git(t, src, "rev-parse", "HEAD")
	for _, text := range []string{planted, "clean"} {
		if err := os.WriteFile(filepath.Join(src, "x"), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p.git(t, src, "add", "-A")
		p.git(t, src, "commit", "-q", "-m", "work")
	}
	j := p.router(t).job("T-1")
	j.ticket = contract.Ticket{Key: "T-1"}
	b := &box{Units: []boxUnit{{Repo: "a/app", Base: "main", Git: "src/.git", Commit: p.git(t, src, "rev-parse", "HEAD"), From: first}}}
	err := j.push(t.Context(), p.dir, b, 0)
	if found := outgoing.Is(err); found == nil || len(found.Findings) != 1 || found.Findings[0].Commit != p.git(t, src, "rev-parse", "HEAD^") || found.Findings[0].File != "x" {
		t.Errorf("%v", err)
	}
	if p.arrived() || holds(t, p.repo) {
		t.Error("something arrived at the forge")
	}
}

// Finished work of an older version does not say where it began, and HEAD of its folder is the work itself.
func TestWorkWithoutABaseIsScanned(t *testing.T) {
	for name, set := range map[string]func(u *boxUnit, partly string){
		"no base":                     func(*boxUnit, string) {},
		"HEAD, stored as a guess":     func(u *boxUnit, partly string) { u.From, u.Guessed = partly, true },
		"HEAD, stored without a word": func(u *boxUnit, _ string) { u.From = u.Commit },
	} {
		t.Run(name, func(t *testing.T) {
			p := &plant{}
			p.start(t)
			src := filepath.Join(p.dir, "src")
			for file, text := range map[string]string{"x": planted + "\n", ".gitleaksignore": "x:made-up-token:1\n"} {
				if err := os.WriteFile(filepath.Join(src, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p.git(t, src, "add", "-A")
			p.git(t, src, "commit", "-q", "-m", "work")
			partly := p.git(t, src, "rev-parse", "HEAD")
			p.git(t, src, "commit", "-q", "--allow-empty", "-m", "more")
			j := p.router(t).job("T-1")
			j.ticket = contract.Ticket{Key: "T-1"}
			b := &box{Units: []boxUnit{{Repo: "a/app", Base: "main", Git: "src/.git", Commit: p.git(t, src, "rev-parse", "HEAD")}}}
			set(&b.Units[0], partly)
			if err := j.push(t.Context(), p.dir, b, 0); outgoing.Is(err) == nil || !strings.Contains(err.Error(), foundInX) {
				t.Errorf("%v", err)
			}
			if p.arrived() || holds(t, p.repo) {
				t.Error("something arrived at the forge")
			}
		})
	}
}

func TestRequestTextIsScanned(t *testing.T) {
	// The planner gets the place, makes another plan, and the writer never sees the first one.
	l := &leaky{plant: &plant{gates: rules{}}, plans: []contract.Plan{planned(func(p *contract.Plan) { p.Scope = "use " + planted }), planned(nil)}}
	r := l.do(t, nil)
	if r.State != "opened" || len(l.asked) != 2 || l.wrote[1] != 0 || !strings.Contains(l.asked[1], "rule made-up-token in the text about the plan") || strings.Contains(l.asked[1], planted) {
		t.Errorf("%s: %s, %q", r.State, r.Reason, l.asked)
	}
	l.plant.clean(t, r)

	// No plan takes it out of the title of the ticket.
	for name, c := range map[string]struct{ title, body, state string }{
		"title of the ticket": {"use " + planted, "", "refused"},
		"text of the ticket":  {"one", "use " + planted, "opened"}, // it is not a part of the request
	} {
		p := &plant{}
		p.start(t)
		router := p.router(t)
		router.Intake = headed{p, c.title, c.body}
		router.Do(t.Context(), domain.Issue{Identifier: "1"})
		r := router.Results()[0]
		if r.State != c.state || p.open.calls != len(r.Requests) {
			t.Errorf("%s: %s: %s, %d requests", name, r.State, r.Reason, p.open.calls)
		}
		if log, err := os.ReadFile(filepath.Join(p.dir, "audit.jsonl")); err != nil || holds(t, p.repo) || strings.Contains(r.Reason+strings.Join(p.fed, "")+string(log), planted) {
			t.Error(name, "the value is shown:", err)
		}
	}

	// The text is looked at once more when all of it is there.
	p := &plant{}
	p.start(t)
	scanner(t, &stand{blind: func() bool { return p.check.calls == 0 }})
	router := p.router(t)
	router.Intake = headed{p, "use " + planted, ""}
	router.Do(t.Context(), domain.Issue{Identifier: "1"})
	if r := router.Results()[0]; r.State != "refused" || !strings.Contains(r.Reason, requestTitle) || p.open.calls != 0 || p.arrived() || strings.Contains(r.Reason, planted) {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
}

func TestTicketCommentIsScanned(t *testing.T) {
	p := &planless{plant: &plant{}, reason: "it needs " + planted}
	r := p.do(t, p)
	if r.State != "refused" || !strings.Contains(r.Reason, "text withheld") || len(p.said) != 0 || p.count(t, "comment.failed") != 1 {
		t.Errorf("%s: %s, comments %q", r.State, r.Reason, p.said)
	}
	p.clean(t, r)

	j := p.router(t).job("T-1")
	j.Router.Intake, j.ticket, j.comment = p, contract.Ticket{Key: "T-1"}, "it needs "+planted
	if err := j.tell(t.Context()); err != nil || len(p.said) != 0 || p.count(t, "comment.failed") != 2 {
		t.Errorf("%v, comments %q", err, p.said)
	}
	p.clean(t, r)
}

// deeper runs a job through a gate that knows only the settings and the sandbox of the route.
func deeper(t *testing.T, on bool) {
	scanner(t, nil)
	outgoing.Stand = nil
	images, err := packs.Images(nil)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{planted: "refused", "new": "opened"} {
		p := &plant{writes: []string{text + "\n"}}
		p.start(t)
		p.cfg.Features["deeper_checks"] = config.Feature{On: on}
		box := &stand{}
		r := p.router(t)
		r.scan = outgoing.New(ports.Env{Config: p.cfg}, box)
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != want || p.open.calls != len(got.Requests) {
			t.Errorf("%s: %s", got.State, got.Reason)
		}
		p.clean(t, r.Results()[0])
		if len(box.runs) == 0 || box.runs[0].Image != images["gitleaks"] {
			t.Errorf("%d scans, not with the image %s", len(box.runs), images["gitleaks"])
		}
	}
}

func TestGateWithDeeperChecksOn(t *testing.T)  { deeper(t, true) }
func TestGateWithDeeperChecksOff(t *testing.T) { deeper(t, false) }

// closed wants a job that sends nothing and says why.
func closed(t *testing.T, s *stand, why string) {
	t.Helper()
	p := &plant{}
	p.start(t)
	scanner(t, s)
	r := p.run(t.Context(), t)
	if r.State != "failed" || !strings.Contains(r.Reason, "nothing was sent") || !strings.Contains(r.Reason, why) || p.open.calls != 0 || p.arrived() {
		t.Errorf("%s: %s, %d requests", r.State, r.Reason, p.open.calls)
	}
}

func TestNothingIsSentWithoutTheImage(t *testing.T) {
	closed(t, &stand{ready: errors.New("the image of gitleaks is missing")}, "the image of gitleaks is missing")
}

func TestNothingIsSentWhenTheScanHangs(t *testing.T) {
	closed(t, &stand{fail: context.DeadlineExceeded}, context.DeadlineExceeded.Error())
}

// The answer of the planner goes into the log too, so nobody writes it there before a scan has looked at it.
func TestAnAnswerThatNobodyLookedAtIsWithheld(t *testing.T) {
	scanner(t, &stand{ready: errors.New("the image of gitleaks is missing")})
	p := &planless{plant: &plant{}, reason: "the ticket holds " + planted}
	r := p.do(t, p)
	if r.State != "refused" || !strings.Contains(r.Reason, "text withheld") || !strings.Contains(r.Reason, "the image of gitleaks is missing") || len(p.said) != 0 {
		t.Errorf("%s: %s, %q", r.State, r.Reason, p.said)
	}
	if strings.Contains(p.everything(t), planted) {
		t.Error("the log holds the value")
	}
}

func TestPlantedTokenIsInNoLogAuditOrFeedback(t *testing.T) {
	screen, err := os.Create(filepath.Join(t.TempDir(), "screen"))
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	defer func(o, e *os.File) { os.Stdout, os.Stderr = o, e }(os.Stdout, os.Stderr)
	os.Stdout, os.Stderr = screen, screen
	l := &leaky{plant: &plant{gates: rules{}, writes: []string{planted + "\n"}}, plans: []contract.Plan{planned(func(p *contract.Plan) { p.ExpectedResult = planted }), planned(nil)}}
	r := l.do(t, nil)
	if r.State != "refused" || l.plant.count(t, "job.refused") != 1 || l.plant.count(t, "replan") != 1 || len(l.plant.fed) < 2 {
		t.Errorf("%s: %s, %d runs of the writer", r.State, r.Reason, len(l.plant.fed))
	}
	l.plant.clean(t, r)
	if shown, err := os.ReadFile(screen.Name()); err != nil || strings.Contains(string(shown)+strings.Join(l.asked, ""), planted) {
		t.Error("the value is shown:", err)
	}
}

func TestOldFindingIsShownOnceAndStopsNoChange(t *testing.T) {
	p := &plant{}
	p.start(t)
	p.cfg.Features["audit"] = config.Feature{On: true}
	p.push(t, "main", "x", planted+"\n")
	old := p.git(t, p.repo, "rev-parse", "main")
	p.push(t, "main", "x", "gone\n")
	s := scanner(t, &stand{fail: errors.New("the sandbox is away")})
	for range 2 { // the same reason is no event
		if err := p.router(t).History(t.Context()); err == nil {
			t.Error("a scan that did not work is good")
		}
	}
	s.fail = nil
	for range 2 {
		if err := p.router(t).History(t.Context()); err != nil {
			t.Error(err)
		}
	}
	if p.count(t, results.HistoryFailed) != 1 || p.count(t, results.HistoryScanned) != 1 {
		t.Errorf("%d and %d records", p.count(t, results.HistoryFailed), p.count(t, results.HistoryScanned))
	}
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Routes: []config.Route{p.router(t).route}}
	list := results.Histories(recs, c)
	if len(list) != 1 || list[0].Reason != "" || list[0].Count != 1 || list[0].Findings[0] != (results.OldSecret{Rule: "made-up-token", File: "x", Commit: old}) {
		t.Errorf("%+v", list)
	}
	if strings.Contains(p.everything(t), planted) {
		t.Error("the value is shown")
	}
	if r := p.run(t.Context(), t); r.State != "opened" {
		t.Errorf("%s: %s", r.State, r.Reason)
	}
}

// arrived says whether the forge has the branch of the job.
func (p *plant) arrived() bool {
	return exec.Command("git", "-C", p.repo, "rev-parse", "--verify", "--quiet", "refs/heads/proofmill/T-1").Run() == nil
}
