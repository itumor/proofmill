package afterwards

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

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/ports"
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

// objects lists everything in a git folder.
func objects(t *testing.T, dir string) string {
	t.Helper()
	out, err := git(t.Context(), dir, nil, nil, "cat-file", "--batch-all-objects", "--batch-check")
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// bringsBack makes a repo with one merged request that took a token out, so its revert brings the token back.
func bringsBack(t *testing.T, id string) string {
	t.Helper()
	bare := remoteWith(t, "99", "other")
	work := filepath.Join(filepath.Dir(bare), "work")
	run := func(args ...string) {
		t.Helper()
		if _, err := git(t.Context(), work, Identity(), nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "settings"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		run("add", ".")
	}
	write("a\n" + planted + "\n")
	run("commit", "-qm", "settings")
	run("checkout", "-qb", "out")
	write("a\n")
	run("commit", "-qm", "take it out")
	run("push", "-q", "origin", "HEAD:refs/pull/"+id+"/head")
	run("checkout", "-q", "main")
	run("merge", "-q", "--no-ff", "-m", "merge", "out")
	run("push", "-q", "origin", "main")
	return bare
}

func TestRevertPushIsScanned(t *testing.T) {
	// b/two is merged last, so its revert would be pushed first.
	f := &fakeForge{remotes: map[string]string{"a/one": bringsBack(t, "1"), "b/two": remoteWith(t, "2", "harmless")}}
	one, two := objects(t, f.remotes["a/one"]), objects(t, f.remotes["b/two"])
	for _, requests := range [][]request{{{repo: "a/one", id: "1", url: "u1"}}, {{repo: "a/one", id: "1", url: "u1"}, {repo: "b/two", id: "2", url: "u2"}}} {
		_, err := revert(t.Context(), f, job{key: "T-1", requests: requests}, "it broke")
		if err == nil || !strings.Contains(err.Error(), "rule made-up-token in settings, line 2, commit ") || strings.Contains(err.Error(), planted) {
			t.Errorf("%d requests: %v", len(requests), err)
		}
	}
	if len(f.opened) != 0 || objects(t, f.remotes["a/one"]) != one || objects(t, f.remotes["b/two"]) != two {
		t.Error("something arrived at the forge")
	}
	if _, err := revert(t.Context(), f, job{key: "T-1", requests: []request{{repo: "b/two", id: "2", url: "u2"}}}, "it broke"); err != nil || len(f.opened) != 1 {
		t.Error("control: a revert without a token:", err)
	}
}

func TestRevertTextIsScanned(t *testing.T) {
	x := newScene(t, "acme/app")
	s, err := Open(x.env)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ title, why, place string }{
		"the reason": {"harmless", "it broke with " + planted, "the text of the revert"},
		"the title":  {"use " + planted, "it broke", "the title of the revert"},
	} {
		f := &fakeForge{remotes: map[string]string{"a/one": remoteWith(t, "1", c.title)}}
		before := objects(t, f.remotes["a/one"])
		_, err := s.revert(t.Context(), f, job{key: jobName, requests: []request{{repo: "a/one", id: "1", url: "u1"}}}, c.why, false)
		if err == nil || !strings.Contains(err.Error(), "rule made-up-token in "+c.place) || strings.Contains(err.Error(), planted) {
			t.Errorf("%s: %v", name, err)
		}
		if len(f.opened) != 0 || objects(t, f.remotes["a/one"]) != before {
			t.Errorf("%s: something arrived at the forge", name)
		}
	}
	x.noValue()
}

// noValue wants that neither the audit log nor the forge and its tracker have the token.
func (x *scene) noValue() {
	x.t.Helper()
	raw, err := os.ReadFile(audit.File(x.env.Data))
	if err != nil || strings.Contains(string(raw), planted) {
		x.t.Error("the audit log shows the value:", err)
	}
	said, err := json.Marshal([]any{x.hub.Issues, x.hub.Comments})
	if err != nil || strings.Contains(string(said), planted) {
		x.t.Error("the tracker shows the value:", err)
	}
}

func TestRepairTicketTextIsScanned(t *testing.T) {
	x, commit := broke(t)
	bad := check("test", "completed", "failure")
	bad["id"], bad["app"] = 5, map[string]any{"slug": "github-actions"}
	x.says(commit, bad)
	x.hub.Logs = map[string]string{"5": "2026-01-01T00:00:00.1Z the server said " + planted + "\n2026-01-01T00:00:00.3Z ##[error]Process completed with exit code 1."}
	for range 4 {
		x.watch()
	}
	steps, last := x.mended(jobName)
	if steps != "rerun kept" || len(x.repairs()) != 0 || !strings.Contains(last.Reason, "rule made-up-token in the text of the ticket") {
		t.Errorf("steps %q, %+v, tickets %+v", steps, last, []stub.Issue(x.repairs()))
	}
	if said, err := json.Marshal([]any{x.hub.Issues, x.hub.Comments, last}); err != nil || strings.Contains(string(said), planted) {
		t.Error("the tracker or the record of the repair shows the value:", err)
	}
}

func TestTicketCommentIsScanned(t *testing.T) {
	x := partScene(t, "acme/app")
	x.add("plan", obj{"plan": contract.Plan{Scope: "the first step", RiskClass: "code", Changes: []contract.Change{{Repo: "acme/app", Files: []string{"a"}}}, Remaining: "use " + planted},
		"ticket": contract.Ticket{Key: jobName, Title: "wrong sum", Body: "text", Author: "ann", URL: x.hub.URL + "/acme/app/issues/7", Labels: []string{"factory", "bug"}}})
	x.add("job.opened", obj{"result": obj{"state": "opened", "requests": x.urls}})
	x.merge(x.urls[0])
	x.must()
	x.must() // it is not tried again and again
	x.want("merged ticket.kept", "open", 0)
	recs, err := x.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	last := string(recs[len(recs)-1].Detail)
	if !strings.Contains(last, "rule made-up-token in the comment on the ticket") || strings.Contains(last, planted) {
		t.Error(last)
	}
}
