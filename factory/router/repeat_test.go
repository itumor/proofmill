package router

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// repeat runs p with the switch on.
func (p *plant) repeat(t *testing.T) Result {
	t.Helper()
	p.start(t)
	return p.stopping(t)
}

func (p *plant) stopping(t *testing.T) Result {
	t.Helper()
	r := p.router(t)
	r.route.RepeatStop = true
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

type repeatRecord struct {
	Step, Repo   string
	Try, Earlier int
	Sum          string `json:"patch_sha256"`
}

// details reads every record of one action.
func details[T any](t *testing.T, p *plant, action string) (out []T) {
	t.Helper()
	recs, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			var one T
			if err := json.Unmarshal(r.Detail, &one); err != nil {
				t.Fatal(err)
			}
			out = append(out, one)
		}
	}
	return out
}

func TestRepeatStopEndsTheJob(t *testing.T) {
	p := &plant{refused: "bad", gates: rules{}} // these gates allow a new plan, and the stop comes before it
	r := p.repeat(t)
	if r.State != "failed" || !strings.HasPrefix(r.Reason, "repeat_stop: try 2 made the same patch as try 1; refused: check ") {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	if len(p.fed) != 2 || p.count(t, "recover") != 1 || p.count(t, "replan") != 0 || p.opened {
		t.Errorf("%d runs of the writer, %d new tries, %d new plans", len(p.fed), p.count(t, "recover"), p.count(t, "replan"))
	}
	got, rounds := details[repeatRecord](t, p, "repeat"), details[repeatRecord](t, p, "round")
	if len(got) != 1 || len(rounds) != 2 || got[0] != (repeatRecord{"checks", "a/app", 2, 1, rounds[1].Sum}) || len(got[0].Sum) != 64 {
		t.Errorf("records %+v, rounds %+v", got, rounds)
	}

	// The ticket is not refused: the next run works on it again.
	p.refused = ""
	if r := p.stopping(t); r.State != "opened" {
		t.Errorf("the next run: %s: %s", r.State, r.Reason)
	}

	// A patch that never came to the checks counts too.
	p = &plant{writes: []string{"AKIA" + strings.Repeat("Q7", 8) + "\n"}}
	if r := p.repeat(t); r.State != "failed" || len(p.fed) != 2 || details[repeatRecord](t, p, "repeat")[0].Step != "build" {
		t.Errorf("a secret: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
}

func TestRepeatStopLetsAChangedPatchRun(t *testing.T) {
	// The first run stops on a repeat. The next one makes another patch, which passes.
	p := &plant{refused: "bad", writes: []string{"a\n", "a\n", "b\n"}}
	if r := p.repeat(t); r.State != "failed" || len(p.fed) != 2 {
		t.Fatalf("%s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
	p.refused = ""
	if r := p.stopping(t); r.State != "opened" || len(p.fed) != 3 {
		t.Errorf("after a repeat: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// Within a job every new patch runs, until the tries are used.
	p = &plant{refused: "bad", writes: []string{"a\n", "b\n", "c\n", "d\n"}}
	if r := p.repeat(t); r.State != "refused" || len(p.fed) != 4 || !strings.Contains(r.Reason, "no try is left") || p.count(t, "repeat") != 0 {
		t.Errorf("new patches: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// One that comes back later names the try that it repeats.
	p = &plant{refused: "bad", writes: []string{"a\n", "b\n", "a\n"}}
	if r := p.repeat(t); r.State != "failed" || len(p.fed) != 3 || !strings.HasPrefix(r.Reason, "repeat_stop: try 3 made the same patch as try 1;") {
		t.Errorf("back again: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// A new plan does not forget what the plan before it led to.
	p = &plant{refused: "bad", gates: rules{}, writes: []string{"a\n", "b\n", "a\n"}}
	if r := p.repeat(t); r.State != "failed" || p.count(t, "replan") != 1 || !strings.HasPrefix(r.Reason, "repeat_stop: try 3 made the same patch as try 1;") {
		t.Errorf("a new plan: %s: %s, %d new plans", r.State, r.Reason, p.count(t, "replan"))
	}
}

func TestRepeatStopIgnoresWhitespace(t *testing.T) {
	p := &plant{refused: "bad", writes: []string{"one two\nthree\n", "one  two\n\n\n\tthree \n"}}
	if r := p.repeat(t); r.State != "failed" || len(p.fed) != 2 || !strings.HasPrefix(r.Reason, "repeat_stop: ") {
		t.Errorf("%s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
	if rounds := details[repeatRecord](t, p, "round"); len(rounds) != 2 || rounds[0].Sum == rounds[1].Sum {
		t.Errorf("control: the patches are the same: %+v", rounds)
	}
}

func TestRepeatStopIsOffByDefault(t *testing.T) {
	p := &plant{refused: "bad"}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "refused" || len(p.fed) != 4 || p.count(t, "repeat") != 0 || !strings.Contains(r.Reason, "no try is left") {
		t.Errorf("%s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}

	// Turning it on makes no new work out of a ticket that is done with.
	if r := p.stopping(t); r.State != "refused" || len(p.fed) != 4 {
		t.Errorf("switched on later: %s: %s, %d runs", r.State, r.Reason, len(p.fed))
	}
}

func TestRepeatStopSparesARedCI(t *testing.T) {
	p := &plant{ci: []string{"failed", "failed", "passed"}}
	if r := p.repeat(t); r.State != "opened" || len(p.fed) != 3 || len(p.heads) != 3 || p.count(t, "repeat") != 0 {
		t.Errorf("%s: %s, %d runs, %d commits", r.State, r.Reason, len(p.fed), len(p.heads))
	}
}

// meaning sees what changed in the files and not how much space is around it.
func TestMeaningOfAPatch(t *testing.T) {
	p := &plant{}
	p.start(t)
	sum := func(script string) string {
		t.Helper()
		clone, tree := t.TempDir(), t.TempDir()+"/tree"
		for _, args := range [][]string{{"git", "clone", "-q", p.repo, clone}, {"cp", "-R", clone, tree}, {"rm", "-rf", tree + "/.git"}, {"sh", "-c", "cd \"$1\" && " + script, "sh", tree}} {
			if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
		}
		u := &unit{repo: "a/app", clone: clone, tree: tree}
		j := &job{Router: &Router{cfg: &config.Config{}, forge: p}}
		if _, err := j.judge(t.Context(), u, ports.Worker{}); err != nil {
			t.Fatal(err)
		}
		s, err := u.meaning(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const ci = ".gitea/workflows/ci.yml"
	base := sum("echo a b > x")
	for _, same := range []string{"printf 'a\\n\\n  b' > x", "echo a b > x; printf 'on:   push\\n\\n' > " + ci} {
		if sum(same) != base {
			t.Errorf("another patch: %s", same)
		}
	}
	all := []string{base}
	for _, other := range []string{"true", "echo a c > x", "echo a b > y", "echo a b > x; chmod +x x", "echo a b > x; rm " + ci, "echo a b > x; : > y", "printf 'a\\0 b' > x", "printf 'a\\0b' > x"} {
		s := sum(other)
		if slices.Contains(all, s) {
			t.Errorf("the same patch as one before: %s", other)
		}
		all = append(all, s)
	}
}
