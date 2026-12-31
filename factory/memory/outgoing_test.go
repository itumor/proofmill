package memory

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

	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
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

// holds says whether a git folder has any object with the token, also one that no branch names.
func holds(t *testing.T, dir string) bool {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "cat-file", "--batch-all-objects", "--batch").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(out), planted)
}

// offer asks for a lesson and wants that nothing of it arrives.
func offer(t *testing.T, c change, place string) {
	t.Helper()
	f := &fake{opens: 1} // so that the forge takes the first request
	d, _ := fakeDesk(t, f)
	objects := func() string {
		out, err := patch.Git(t.Context(), f.url, nil, nil, "cat-file", "--batch-all-objects", "--batch-check")
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	before := objects()
	_, _, err := d.request(t.Context(), c)
	if err == nil || !strings.Contains(err.Error(), "rule made-up-token in "+place) || strings.Contains(err.Error(), planted) {
		t.Error(err)
	}
	if objects() != before || holds(t, f.url) || f.opens != 1 {
		t.Error("something arrived at the forge")
	}
}

func TestLessonPushIsScanned(t *testing.T) {
	offer(t, change{branch: "lesson-x", title: "Lesson", body: "b", write: map[string]string{"lessons/a/b/x.md": "text\n" + planted + "\n"}}, "lessons/a/b/x.md, line 2, commit ")

	f := &fake{opens: 1}
	d, _ := fakeDesk(t, f)
	if _, _, err := d.request(t.Context(), change{branch: "lesson-x", title: "Lesson", body: "b", write: map[string]string{"lessons/a/b/x.md": "text\n"}}); err != nil || f.opens != 2 {
		t.Error("control: a lesson without a token:", err)
	}
}

func TestLessonTextIsScanned(t *testing.T) {
	write := map[string]string{"lessons/a/b/x.md": "text\n"}
	offer(t, change{branch: "lesson-x", title: "Lesson", body: "b\nuse " + planted, write: write}, "the text of the request, line 2")
	offer(t, change{branch: "lesson-x", title: "Use " + planted, body: "b", write: write}, "the title of the request, line 1")
}
