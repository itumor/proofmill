package router

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/internal/domain"
)

const oldList = "# Changes\n\n- old\n"

// listed is a plant whose repo has a list in x. The writer adds ours to it, and the base gets theirs meanwhile.
func listed(t *testing.T, before, ours, theirs string, more ...string) *plant {
	t.Helper()
	p := clashing(t, &plant{writes: append([]string{ours}, more...)})
	p.push(t, "main", "x", before)
	p.then = func() { p.push(t, "main", "x", theirs) }
	return p
}

// keeping runs p with a list of files in which both sides are kept.
func (p *plant) keeping(t *testing.T, files ...string) Result {
	t.Helper()
	r := p.router(t)
	r.route.KeepBoth = files
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

// solvedBy checks that the conflict is solved, by whom, after how many runs of the writer, and what x is.
func (p *plant) solvedBy(t *testing.T, r Result, by string, runs int, x string) {
	t.Helper()
	seen, last := p.conflicts(t)
	if r.State != "opened" || r.Reason != "" || strings.Join(seen, " ") != "found solved" || last.By != by || !slices.Contains(last.Files, "x") || len(p.fed) != runs || len(p.tries(t)) != 1 {
		t.Errorf("%s: %q, records %q, %+v, %d runs of the writer, %+v", r.State, r.Reason, seen, last, len(p.fed), p.tries(t))
	}
	if got := p.file(t, "x"); got != strings.TrimSpace(x) {
		t.Errorf("x is %q, wanted %q", got, x)
	}
}

func TestKeepBothKeepsTwoAddedEntries(t *testing.T) {
	for name, c := range map[string]struct{ before, ours, theirs, want string }{
		"at the end":       {oldList, oldList + "- ours\n", oldList + "- theirs\n", oldList + "- theirs\n- ours\n"},
		"above the rest":   {oldList, "# Changes\n\n- ours\n- old\n", "# Changes\n\n- theirs\n- old\n", "# Changes\n\n- theirs\n- ours\n- old\n"},
		"no end of line":   {"# Changes\n\n- old", "# Changes\n\n- ours\n- old", "# Changes\n\n- theirs\n- old", "# Changes\n\n- theirs\n- ours\n- old"},
		"an empty file":    {"", "- ours\n", "- theirs\n", "- theirs\n- ours\n"},
		"blocks are whole": {oldList, oldList + "- ours\n  more\n", oldList + "- theirs\n  more\n", oldList + "- theirs\n  more\n- ours\n  more\n"},
		"other places too": {oldList, "top\n" + oldList + "- ours\n", "# Changes\n\n- new\n- old\n- theirs\n", "top\n# Changes\n\n- new\n- old\n- theirs\n- ours\n"},
		"ours has more":    {oldList, oldList + "- same\n- ours\n", oldList + "- same\n", oldList + "- same\n- ours\n"},
		"both have more":   {oldList, oldList + "- same\n- ours\n", oldList + "- same\n- theirs\n", oldList + "- same\n- theirs\n- ours\n"},
		"more above it":    {oldList, oldList + "- ours\n- same\n", oldList + "- same\n", oldList + "- ours\n- same\n"},
		"a blank between":  {oldList, oldList + "\n## ours\n", oldList + "\n## theirs\n", oldList + "\n## theirs\n\n## ours\n"},
		"text like a diff": {oldList, oldList + "@@ -1,2 +1,2 @@\n", oldList + "=======\n", oldList + "=======\n@@ -1,2 +1,2 @@\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := listed(t, c.before, c.ours, c.theirs)
			p.solvedBy(t, p.keeping(t, "CHANGELOG.md", "x"), "git", 1, c.want)
			parents := strings.Fields(p.git(t, p.repo, "log", "-1", "--format=%P", "proofmill/T-1"))
			if len(parents) != 2 || parents[1] != p.git(t, p.repo, "rev-parse", "main") {
				t.Errorf("no merge of the newest base: %v", parents)
			}
		})
	}
	t.Run("the CI runs on the result", func(t *testing.T) {
		t.Parallel()
		p := listed(t, oldList, oldList+"- ours\n", oldList+"- theirs\n")
		p.keeping(t, "x")
		if len(p.heads) != 2 || p.heads[1] != p.head() {
			t.Errorf("the forge was asked about %q", p.heads)
		}
	})
	t.Run("the checks can refuse the result", func(t *testing.T) {
		t.Parallel()
		p := listed(t, oldList, oldList+"- ours\n", oldList+"- theirs\n")
		then := p.then
		p.then = func() { then(); p.refused = "it does not build" }
		r := p.keeping(t, "x")
		if seen, _ := p.conflicts(t); strings.Join(seen, " ") != "found kept" || !strings.Contains(r.Reason, "it does not build") || p.file(t, "x") != strings.TrimSpace(oldList+"- ours\n") {
			t.Errorf("%s: %q, records %q", r.State, r.Reason, seen)
		}
	})
}

func TestKeepBothLeavesARemovedLineToTheWriter(t *testing.T) {
	const solved = "# Changes\n\n- solved\n"
	for name, c := range map[string]struct{ before, ours, theirs string }{
		"ours removed":      {oldList, "# Changes\n\n- ours\n", oldList + "- theirs\n"},
		"theirs removed":    {oldList, oldList + "- ours\n", "# Changes\n\n- theirs\n"},
		"ours changed":      {oldList, "# Changes\n\n- old, ours\n", oldList + "- theirs\n"},
		"theirs changed":    {oldList, oldList + "- ours\n", "# Changes\n\n- old, theirs\n"},
		"far away":          {oldList + "a\nb\nc\nd\ne\n", oldList + "a\nb\nc\nd\ne\n- ours\n", "# Changes!\n\n- old\na\nb\nc\nd\ne\n- theirs\n"},
		"the end of a line": {"- old", "- old\n- ours\n", "- old\n- theirs\n"},
		"an open last line": {oldList, oldList + "- ours", oldList + "- theirs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := listed(t, c.before, c.ours, c.theirs, solved)
			p.solvedBy(t, p.keeping(t, "x"), "writer", 2, solved)
		})
	}
	t.Run("new on both sides", func(t *testing.T) {
		t.Parallel()
		p := clashing(t, &plant{writes: []string{"ours\n", solved}})
		p.solvedBy(t, p.keeping(t, "x"), "writer", 2, solved)
	})
	t.Run("a repo that says it is no text", func(t *testing.T) {
		t.Parallel()
		p := listed(t, oldList, oldList+"- ours\n", oldList+"- theirs\n")
		p.push(t, "main", ".gitattributes", "x -merge\n")
		r := p.keeping(t, "x")
		if seen, _ := p.conflicts(t); strings.Join(seen, " ") != "found kept" || !strings.Contains(r.Reason, "keeps only one") {
			t.Errorf("%q, records %q", r.Reason, seen)
		}
	})
}

func TestKeepBothLeavesOtherFilesToTheWriter(t *testing.T) {
	const both = oldList + "- solved\n"
	for name, files := range map[string][]string{
		"no list": nil, "another file": {"CHANGELOG.md"}, "no pattern": {"*"}, "a folder of that name": {"docs/x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := listed(t, oldList, oldList+"- ours\n", oldList+"- theirs\n", both)
			p.solvedBy(t, p.keeping(t, files...), "writer", 2, both)
		})
	}
	// With one file outside the list the writer gets all of them, and nothing is staged before.
	t.Run("a mix", func(t *testing.T) {
		t.Parallel()
		p := &plant{}
		p.start(t)
		for _, f := range []string{"x", "y"} {
			p.push(t, "main", f, oldList)
		}
		clone := filepath.Join(p.dir, "clone")
		p.git(t, p.dir, "clone", "-q", p.repo, clone)
		commit := func(from, line string) string {
			p.git(t, clone, "checkout", "-q", "--detach", from)
			for _, f := range []string{"x", "y"} {
				if err := os.WriteFile(filepath.Join(clone, f), []byte(oldList+line), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p.git(t, clone, "commit", "-q", "-a", "-m", line)
			return p.git(t, clone, "rev-parse", "HEAD")
		}
		base := p.git(t, clone, "rev-parse", "HEAD")
		ours, theirs := commit(base, "- ours\n"), commit(base, "- theirs\n")
		p.git(t, clone, "checkout", "-q", "--detach", ours)
		if err := exec.Command("git", "-C", clone, "-c", "user.name=t", "-c", "user.email=t@localhost", "merge", "-q", theirs).Run(); err == nil {
			t.Fatal("control: there has to be a conflict")
		}
		for _, c := range []struct {
			list []string
			kept bool
			left int // files in conflict
		}{{[]string{"x"}, false, 2}, {[]string{"x", "y"}, true, 0}} {
			j := &job{Router: &Router{route: config.Route{KeepBoth: c.list}}}
			kept, err := j.keepBoth(t.Context(), clone, 7, []string{"x", "y"}, base, theirs, ours)
			sides, _ := unmerged(t.Context(), clone)
			if err != nil || kept != c.kept || len(sides) != c.left {
				t.Errorf("%q: %v, %v, in conflict %v", c.list, kept, err, sides)
			}
		}
		if got := p.git(t, clone, "show", ":y"); got != strings.TrimSpace(oldList+"- theirs\n- ours") {
			t.Errorf("y is %q", got)
		}
	})
}

// A refused ticket runs again when its print changed, so the runs of the writer show what counts as a change.
func TestKeepBothMakesNoNewWork(t *testing.T) {
	p := &plant{refused: "no", cfg: &config.Config{Limits: map[string]float64{"repair_rounds": 0}}}
	p.start(t)
	for i, c := range []struct {
		change func(*config.Route)
		runs   int
	}{{func(*config.Route) {}, 1}, {func(r *config.Route) { r.KeepBoth = []string{"CHANGELOG.md"} }, 1},
		{func(r *config.Route) { r.Pack = []string{"other"} }, 2}} { // the last one is the control
		r := p.router(t)
		c.change(&r.route)
		if r.Do(t.Context(), domain.Issue{Identifier: "1"}); len(p.fed) != c.runs {
			t.Errorf("%d: %d runs of the writer, wanted %d", i, len(p.fed), c.runs)
		}
	}
}
