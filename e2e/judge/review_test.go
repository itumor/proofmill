package judge

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

const (
	approves  = `echo '{"verdict":"approve","findings":[]}' > review.json`
	complains = `echo '{"verdict":"reject","findings":[{"file":"times.sh","line":1,"severity":"major","problem":"I do not like it"}]}' > review.json`
)

func reviewer(script string) map[string]ports.Worker {
	return map[string]ports.Worker{"reviewer": {Image: alpine, Model: "bench/reviewer", Command: []string{"sh", "-c", script}}}
}

// Feature 7, inside a job.
func TestReview(t *testing.T) {
	j := job{base: shop, worker: repair, plan: plan("code", "sh test.sh", "times.sh"), body: "Multiply. SECRET-REASON-OF-NOBODY"}
	for name, c := range map[string]struct {
		script string
		want   string // empty: passes
	}{
		"approves":                  {approves, ""},
		"complains":                 {complains, `check "review" failed`},
		"says nothing":              {"true", "no usable answer"},
		"breaks":                    {"exit 3", "exit code 3"},
		"answers with a host link":  {"ln -s /etc/hosts review.json", "not a normal file"},
		"sees only ticket and diff": {`[ "$(ls | tr '\n' ' ')" = "PROMPT.md change.diff " ] && ! grep -rq "a change" ../job/plan.json && ` + approves, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := j
			j.models = reviewer(c.script)
			if r := run(t, j); c.want != "" {
				r.refused(t, c.want)
			} else if r.passed(t); r.find("review").Result != "passed" {
				t.Error(r.show())
			}
		})
	}
	t.Run("a finding goes back to the writer", func(t *testing.T) {
		t.Parallel()
		j := j
		j.rounds = 1
		j.models = reviewer(`if grep -q '^+# explained' change.diff; then ` + approves + `; else ` + complains + `; fi`)
		j.worker = `if grep -q 'I do not like it' ../job/feedback.txt; then echo '# explained' >> times.sh; else ` + repair + `; fi`
		run(t, j).passed(t)
	})
	t.Run("the writer's model is refused", func(t *testing.T) {
		t.Parallel()
		j := j
		w := reviewer(approves)["reviewer"]
		w.Model = "bench/writer"
		j.models = map[string]ports.Worker{"reviewer": w}
		run(t, j).refused(t, "same model as the writer")
	})
	t.Run("no reviewer", func(t *testing.T) {
		t.Parallel()
		if r := run(t, j); r.find("review").Result != "skipped" {
			t.Error(r.show())
		}
		j := j
		j.features = map[string]config.Feature{"review_agent": {On: true}}
		run(t, j).refused(t, "the review has no model")
	})
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		j := j
		j.models = reviewer(complains)
		j.features = map[string]config.Feature{"review_agent": off()}
		run(t, j).passed(t)
	})
}

// The settings of make review-score need only the key.
func TestReviewerSettings(t *testing.T) {
	c, err := config.Load("reviewer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Problems(); len(p) > 0 {
		t.Error(p)
	}
}

// newLines names every line of the new files that a diff shows, as file:line.
func newLines(diff string) map[string]bool {
	shown, file, line := map[string]bool{}, "", 0
	for _, l := range strings.Split(diff, "\n") {
		if name, ok := strings.CutPrefix(l, "+++ b/"); ok {
			file = name
		} else if strings.HasPrefix(l, "@@ ") {
			fmt.Sscanf(l[strings.Index(l, "+"):], "+%d", &line)
		} else if strings.HasPrefix(l, "+") || strings.HasPrefix(l, " ") {
			shown[fmt.Sprintf("%s:%d", file, line)] = true
			line++
		}
	}
	return shown
}

// The 20 cases, with reviewers that are known to be good and bad. A real model is measured with
// the same command: make review-score
func TestReviewScore(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	const cases = "testdata/review"
	names, _ := filepath.Glob(cases + "/*/case.yaml")
	if len(names) != 20 {
		t.Fatalf("want 20 cases, got %d", len(names))
	}
	var know strings.Builder
	know.WriteString("case $(sha256sum change.diff | cut -c1-64) in\n")
	defects := 0
	for _, n := range names {
		var c struct {
			Defect *struct {
				File     string
				From, To int
				Also     []string
			}
		}
		b, _ := os.ReadFile(n)
		if err := yaml.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		// git counts the lines of each hunk, so a patch that was edited by hand and is broken fails here.
		patch := filepath.Join(filepath.Dir(n), "change.diff")
		if out, err := exec.Command("git", "apply", "--numstat", patch).CombinedOutput(); err != nil {
			t.Errorf("%s: %s", patch, out)
		}
		if c.Defect == nil {
			continue
		}
		defects++
		diff, _ := os.ReadFile(patch)
		shown := newLines(string(diff))
		for _, place := range append(c.Defect.Also, fmt.Sprintf("%s:%d", c.Defect.File, c.Defect.From), fmt.Sprintf("%s:%d", c.Defect.File, c.Defect.To)) {
			if strings.Contains(place, ":") && !shown[place] {
				t.Errorf("%s: the reviewer does not see %s", n, place)
			}
		}
		a, _ := json.Marshal(map[string]any{"verdict": "reject", "findings": []any{map[string]any{"file": c.Defect.File, "line": c.Defect.From, "severity": "major", "problem": "x"}}})
		fmt.Fprintf(&know, "%x) echo '%s' > review.json ;;\n", sha256.Sum256(diff), a)
	}
	if defects != 10 {
		t.Fatalf("want 10 defects, got %d", defects)
	}
	know.WriteString("*) " + approves + " ;;\nesac")
	for name, c := range map[string]struct {
		script string
		ok     bool
	}{"good": {know.String(), true}, "always approves": {approves, false}, "always complains": {complains, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := &bench{job: &job{image: alpine, worker: "true", models: reviewer(c.script)}}
			cfg := &config.Config{Dir: t.TempDir(), Routes: make([]config.Route, 1), Features: map[string]config.Feature{
				"model_choice": {On: true, Settings: map[string]any{"provider": "bench", "bench": b}}}}
			err := command.All["review-score"].Run(t.Context(), command.Env{Config: cfg}, []string{cases})
			if c.ok != (err == nil) || (err != nil && !strings.Contains(err.Error(), "not good enough")) {
				t.Error(err)
			}
		})
	}
}
