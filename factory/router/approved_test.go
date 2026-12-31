package router

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// office is a plant with a reviewer, whose change has code and a document. The main branch gets another text for the
// document, so that one is in conflict and the code is not.
type office struct {
	*plant
	body   string              // of the ticket
	edits  []map[string]string // what each run of the writer changes in the files that it gets
	given  []map[string]string // these files
	review func(n int, in ports.CheckIn) contract.Evidence
	asked  []*ports.Approved // what each review got
	notes  []string
	noted  int   // calls
	mute   error // of the forge for a comment
}

const (
	oldCode = "one\n\ntwo\n\nthree\n\nfour\n\nfive\n"
	ourCode = "ONE\n\ntwo\n\nthree\n\nfour\n\nFIVE\n"
	united  = "ours\ntheirs\n"
	old     = "major code.txt:1: the new provider is not connected yet"
)

func (o *office) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, p, err := o.plant.Ticket(ctx, i)
	t.Body = o.body
	return t, p, err
}

func (o *office) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, used, err := o.plant.Plan(ctx, in)
	p.Changes[0].Files = []string{"code.txt", "doc.md"}
	return p, used, err
}

func (o *office) Check(_ context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	o.asked = append(o.asked, in.Approved)
	e := o.review(len(o.asked), in)
	e.Name = "review"
	return []contract.Evidence{e}, contract.Usage{Measured: true}, nil
}

func (o *office) Note(_ context.Context, repo, id, text string) error {
	if o.noted++; o.mute != nil {
		return o.mute
	}
	o.notes = append(o.notes, repo+" "+id+" "+text)
	return nil
}

// clerk is the writer of an office.
type clerk struct {
	ports.Sandbox
	*office
}

func (d clerk) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	d.fed = append(d.fed, r.Feedback)
	if len(d.fed) == d.killAt {
		d.kill()
		return ports.Outcome{}, errors.New("killed")
	}
	files := map[string]string{}
	err := filepath.WalkDir(r.Source, func(file string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			if err == nil && e.Name() == ".git" {
				return fs.SkipDir
			}
			return err
		}
		name, _ := filepath.Rel(r.Source, file)
		b, err := os.ReadFile(file)
		files[name] = string(b)
		return err
	})
	if err != nil {
		return ports.Outcome{}, err
	}
	d.given = append(d.given, maps.Clone(files))
	maps.Copy(files, d.edits[min(len(d.fed), len(d.edits))-1])
	for name, text := range files {
		to := filepath.Join(r.Result, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.WriteFile(to, []byte(text), 0o644)); err != nil {
			return ports.Outcome{}, err
		}
	}
	return ports.Outcome{Usage: contract.Usage{Measured: true}}, nil
}

// mutely is a forge that cannot write a comment.
type mutely struct{ ports.Forge }

func newOffice(t *testing.T, review func(int, ports.CheckIn) contract.Evidence, edits ...map[string]string) *office {
	t.Helper()
	o := &office{plant: &plant{cfg: &config.Config{}}, review: review,
		edits: append([]map[string]string{{"code.txt": ourCode, "doc.md": "ours\n"}}, edits...)}
	clashing(t, o.plant)
	o.push(t, "main", "code.txt", oldCode)
	o.push(t, "main", "doc.md", "before\n")
	o.then = func() { o.moves(t) }
	return o
}

// moves is what somebody else merges.
func (o *office) moves(t *testing.T) {
	t.Helper()
	o.push(t, "main", "other.txt", "new\n")
	o.push(t, "main", "doc.md", "theirs\n")
}

func (o *office) router(t *testing.T) *Router {
	t.Helper()
	r := o.plant.router(t)
	r.Intake, r.planner, r.forge, r.checks, r.writer = o, o, o, []ports.Check{o.plant, o}, clerk{office: o}
	return r
}

func (o *office) run(ctx context.Context, t *testing.T) Result {
	t.Helper()
	r := o.router(t)
	r.Do(ctx, domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func (o *office) mend(t *testing.T) []Result {
	t.Helper()
	s, _ := o.State(t.Context(), "", "")
	if _, err := o.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": s.State, "conflict": s.Conflict}); err != nil {
		t.Fatal(err)
	}
	r := o.router(t)
	if err := r.Mend(t.Context(), func() (func(), bool) { return func() {}, true }); err != nil {
		t.Fatal(err)
	}
	return r.Results()
}

// last is the evidence of the review in the newest round of the log.
func (o *office) last(t *testing.T) (e contract.Evidence) {
	t.Helper()
	recs, err := o.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		var round struct{ Evidence []contract.Evidence }
		if r.Action == "round" && json.Unmarshal(r.Detail, &round) == nil {
			for _, one := range round.Evidence {
				if one.Name == "review" {
					e = one
				}
			}
		}
	}
	return e
}

func approves(log string) contract.Evidence {
	return contract.Evidence{Result: "passed", Summary: "m2: approve", Log: log}
}

func rejects(log string) contract.Evidence {
	return contract.Evidence{Result: "failed", Summary: "m2: reject", Log: log}
}

// whimsical approves the change, and after the conflict it rejects a place that is the same as before. As the
// built-in review does it, that place counts only as minor when there was an approval.
func whimsical(n int, in ports.CheckIn) contract.Evidence {
	switch {
	case n == 1:
		return approves("minor code.txt:9: FIRST")
	case in.Approved == nil:
		return rejects(old)
	}
	return approves("minor code.txt:1: the new provider is not connected yet, @team" + ports.Doubted)
}

func TestAnApprovedPlaceStaysApprovedAfterAConflict(t *testing.T) {
	o := newOffice(t, whimsical, map[string]string{"doc.md": united})
	r := o.run(t.Context(), t)
	seen, _ := o.conflicts(t)
	if tries := o.tries(t); r.State != "opened" || r.Reason != "" || strings.Join(seen, " ") != "found solved" || len(o.fed) != 2 || len(tries) != 1 || tries[0].Step != "conflict" {
		t.Fatalf("%s: %q, %q, %d runs of the writer, %+v", r.State, r.Reason, seen, len(o.fed), tries)
	}
	if e := o.last(t); e.Result != "passed" || !strings.Contains(e.Log, ports.Doubted) {
		t.Errorf("the review: %+v", e)
	}
	if o.file(t, "doc.md") != strings.TrimSpace(united) || o.file(t, "code.txt") != strings.TrimSpace(ourCode) {
		t.Error("another change is on the branch")
	}
	if len(o.asked) != 2 || o.asked[0] != nil || o.asked[1] == nil {
		t.Fatalf("the reviews got %+v", o.asked)
	}
	a := o.asked[1]
	if !strings.Contains(string(a.Patch), "+ONE") || !strings.Contains(string(a.Patch), "+ours") || strings.Contains(string(a.Patch), "theirs") || !strings.Contains(a.Findings, "FIRST") ||
		!slices.Equal(a.Conflict, []string{"doc.md"}) || !slices.Equal(a.Target, []string{"other.txt"}) ||
		!strings.Contains(string(a.Different), "+theirs") || strings.Contains(string(a.Different), "ONE") || strings.Contains(string(a.Different), "other.txt") {
		t.Errorf("%+v\n%s\n%s", a, a.Patch, a.Different)
	}
	if len(o.notes) != 1 || !strings.HasPrefix(o.notes[0], "a/app 1 ") || !strings.Contains(o.notes[0], "```text\nminor code.txt:1: the new provider is not connected yet, @team\n```") ||
		!strings.Contains(o.notes[0], o.head()) || strings.Contains(o.notes[0], "FIRST") {
		t.Errorf("%q", o.notes)
	}

	t.Run("a forge without comments", func(t *testing.T) {
		o := newOffice(t, whimsical, map[string]string{"doc.md": united})
		r := o.router(t)
		r.forge = mutely{o}
		r.Do(t.Context(), domain.Issue{Identifier: "1"})
		if got := r.Results()[0]; got.State != "opened" || got.Reason != "" || len(o.asked) != 2 || o.noted != 0 {
			t.Errorf("%+v", got)
		}
	})
	t.Run("a secret in the comment", func(t *testing.T) {
		o := newOffice(t, func(n int, _ ports.CheckIn) contract.Evidence {
			if n == 1 {
				return approves("")
			}
			return approves("minor code.txt:1: " + planted + ports.Doubted)
		}, map[string]string{"doc.md": united})
		r := o.run(t.Context(), t)
		recs, _ := o.log.Records()
		withheld := slices.ContainsFunc(recs, func(r audit.Record) bool {
			return r.Action == "review.note" && strings.Contains(string(r.Detail), "withheld")
		})
		if r.State != "opened" || o.noted != 0 || !withheld {
			t.Errorf("%+v, %q", r, o.notes)
		}
	})
}

func TestAMistakeInTheSolvedConflictIsRefused(t *testing.T) {
	pushed := ""
	o := newOffice(t, nil, map[string]string{"doc.md": "wrong\n"}, map[string]string{"doc.md": united})
	o.review = func(n int, in ports.CheckIn) contract.Evidence {
		if n == 3 {
			pushed = o.file(t, "doc.md")
		}
		if strings.Contains(string(in.Patch), "+wrong") {
			return rejects("major doc.md:1: a text is lost")
		}
		return approves("")
	}
	r := o.run(t.Context(), t)
	if r.State != "opened" || r.Reason != "" || len(o.fed) != 3 || len(o.tries(t)) != 2 || !strings.Contains(o.fed[2], "a text is lost") || o.file(t, "doc.md") != strings.TrimSpace(united) {
		t.Errorf("%+v, %q, %+v", r, o.fed, o.tries(t))
	}
	if pushed != "ours" {
		t.Errorf("the refused result is on the branch: %q", pushed)
	}
	if len(o.asked) != 3 || o.asked[1] == nil || o.asked[2] == nil || len(o.notes) != 0 {
		t.Errorf("the reviews got %+v, and the request %q", o.asked, o.notes)
	}

	// Nobody repairs it, so a person goes on and the request stays as it was.
	o = newOffice(t, func(n int, in ports.CheckIn) contract.Evidence {
		if n > 1 {
			return rejects("major doc.md:1: a text is lost")
		}
		return approves("")
	}, map[string]string{"doc.md": "wrong\n"})
	r = o.run(t.Context(), t)
	if seen, _ := o.conflicts(t); seen[len(seen)-1] != "kept" || !strings.Contains(r.Reason, "a person has to solve") || o.file(t, "doc.md") != "ours" {
		t.Errorf("%+v, %q", r, seen)
	}
}

func TestAFindingOfBothReviewsGoesToTheWriterWithAllFiles(t *testing.T) {
	const both = old + " (a second review agreed)"
	o := newOffice(t, func(_ int, in ports.CheckIn) contract.Evidence {
		if in.Approved != nil {
			return rejects(both)
		}
		return approves("")
	}, map[string]string{"doc.md": united}, map[string]string{"code.txt": strings.Replace(ourCode, "ONE", "CONNECTED", 1)})
	r := o.run(t.Context(), t)
	if r.State != "opened" || r.Reason != "" || len(o.given) != 3 || len(o.tries(t)) != 2 || !strings.Contains(o.fed[2], both) {
		t.Fatalf("%+v, %d runs, %+v", r, len(o.given), o.tries(t))
	}
	if got := slices.Sorted(maps.Keys(o.given[1])); !slices.Equal(got, []string{"doc.md"}) {
		t.Errorf("control: the conflict alone: %q", got)
	}
	if got := o.given[2]; got["code.txt"] != ourCode || got["doc.md"] != united || got["other.txt"] != "new\n" {
		t.Errorf("the repair got %q", got)
	}
	if !strings.HasPrefix(o.file(t, "code.txt"), "CONNECTED") || len(o.notes) != 0 {
		t.Errorf("%q, %q", o.file(t, "code.txt"), o.notes)
	}
	if o.asked[2] != nil {
		t.Error("the repair changed what was approved, and the approval still counts")
	}
}

// reads is a tracker that says which text a ticket has now.
type reads struct {
	*office
	now string
}

func (r reads) TextNow(context.Context, contract.Ticket) (string, error) {
	return contract.TextHash("one", r.now), nil
}

func TestAnEarlierApprovalThatDoesNotCount(t *testing.T) {
	solved := map[string]string{"doc.md": united}
	for name, c := range map[string]struct {
		first contract.Evidence // of the review
		moves func(*testing.T, *office)
		want  bool
	}{
		"control": {first: approves(""), want: true},
		"lines only moved": {first: approves(""), want: true, moves: func(t *testing.T, o *office) {
			o.push(t, "main", "code.txt", strings.Replace(oldCode, "three", "new\n\nthree\n\nnew", 1))
		}},
		"the review skipped": {first: contract.Evidence{Result: "skipped", Summary: "no model has the role reviewer"}},
		"more than the conflict changed": {first: approves(""), moves: func(t *testing.T, o *office) { // it did a part of the change
			o.push(t, "main", "code.txt", strings.Replace(oldCode, "one", "ONE", 1))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newOffice(t, func(n int, _ ports.CheckIn) contract.Evidence {
				if n == 1 {
					return c.first
				}
				return approves("")
			}, solved)
			o.then = func() {
				if c.moves != nil {
					c.moves(t, o)
				}
				o.moves(t)
			}
			if r := o.run(t.Context(), t); r.State != "opened" || r.Reason != "" || len(o.asked) != 2 || (o.asked[1] != nil) != c.want {
				t.Errorf("%+v, the reviews got %+v", r, o.asked)
			}
		})
	}
	t.Run("another ticket", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{"", "and something else"} { // the first one is the control
			o := newOffice(t, func(int, ports.CheckIn) contract.Evidence { return approves("") }, solved)
			ctx, cancel := context.WithCancel(t.Context())
			o.kill, o.killAt = cancel, 2
			if r := o.run(ctx, t); r.State != "failed" {
				t.Fatalf("control: it is killed in the conflict: %+v", r)
			}
			o.killAt, o.body, o.edits = 0, body, []map[string]string{solved}
			if r := o.run(t.Context(), t); r.State != "opened" || len(o.asked) != 2 || (o.asked[1] != nil) != (body == "") {
				t.Errorf("%q: %+v, the reviews got %+v", body, r, o.asked)
			}
		}
	})
	t.Run("another ticket, which only the tracker knows", func(t *testing.T) {
		t.Parallel()
		for _, now := range []string{"", "and something else"} { // the first one is the control
			o := newOffice(t, func(int, ports.CheckIn) contract.Evidence { return approves("") }, solved)
			r := o.router(t)
			r.Intake = reads{o, now}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			if len(o.asked) != 2 || (o.asked[1] != nil) != (now == "") {
				t.Errorf("%q: %+v, the reviews got %+v", now, r.Results(), o.asked)
			}
		}
	})
	t.Run("another plan", func(t *testing.T) {
		t.Parallel()
		plan := contract.Plan{Scope: "s"}
		b := &box{Plan: plan, Units: []boxUnit{{Evidence: []contract.Evidence{{Name: "review", Result: "passed"}}}}}
		j := &job{Router: &Router{}, plan: plan}
		if j.approval(t.Context(), b, 0) == nil {
			t.Error("control: the same plan")
		}
		j.plan.Scope = "more"
		if j.approval(t.Context(), b, 0) != nil {
			t.Error("the approval counts for another plan")
		}
	})
}

func TestAnApprovalCountsAfterARestart(t *testing.T) {
	o := newOffice(t, whimsical, map[string]string{"doc.md": united})
	o.then = func() {}
	if r := o.run(t.Context(), t); r.State != "opened" || len(o.asked) != 1 {
		t.Fatalf("%+v", r)
	}
	o.moves(t)
	o.mute = errors.New("POST /comments: 502 Bad Gateway")
	if got := o.mend(t); len(got) != 1 || got[0].State != "opened" || got[0].Reason != "" || len(o.tries(t)) != 1 {
		t.Fatalf("%+v, %+v", got, o.tries(t))
	}
	if len(o.asked) != 2 || o.asked[1] == nil || !strings.Contains(o.asked[1].Findings, "FIRST") {
		t.Fatalf("the review got %+v", o.asked[1])
	}
	if o.noted == 0 || len(o.notes) != 0 {
		t.Fatalf("control: the forge takes no comment: %d, %q", o.noted, o.notes)
	}
	if o.mend(t); len(o.notes) != 0 {
		t.Fatalf("control: it still takes none: %q", o.notes)
	}
	o.mute = nil
	for range 3 {
		if got := o.mend(t); len(got) != 0 {
			t.Errorf("a comment is no job: %+v", got)
		}
	}
	if len(o.notes) != 1 || !strings.Contains(o.notes[0], "not connected yet") || len(o.fed) != 2 {
		t.Errorf("%q", o.notes)
	}
}

func TestTouched(t *testing.T) {
	const head = "diff --git a/f b/f\nindex 1..2 100644\n--- a/f\n+++ b/f\n"
	same := func(a, b string) bool {
		x, ok1 := touched([]byte(a))
		y, ok2 := touched([]byte(b))
		return ok1 && ok2 && maps.Equal(x, y)
	}
	for name, c := range map[string]struct {
		a, b string
		want bool
	}{
		"other numbers and context": {head + "@@ -1,2 +1,2 @@\n a\n-b\n+c\n", head + "@@ -9,2 +9,2 @@ func\n z\n-b\n+c\n", true},
		"another line":              {head + "@@ -1 +1 @@\n-b\n+c\n", head + "@@ -1 +1 @@\n-b\n+d\n", false},
		"another removed line":      {head + "@@ -1 +1 @@\n-b\n+c\n", head + "@@ -1 +1 @@\n-a\n+c\n", false},
		"no line end":               {head + "@@ -1 +1 @@\n-b\n+c\n", head + "@@ -1 +1 @@\n-b\n+c\n\\ No newline at end of file\n", false},
		"a line like a header":      {head + "@@ -1 +1 @@\n--- x mode \n+c\n", head + "@@ -1 +1 @@\n+c\n", false},
		"the mode":                  {"diff --git a/f b/f\nold mode 100644\nnew mode 100755\n", "diff --git a/f b/f\n", false},
		"binary":                    {"diff --git a/f b/f\nindex 1..2\nGIT binary patch\nliteral 1\nIcmZ\n", "diff --git a/f b/f\nindex 1..2\nGIT binary patch\nliteral 1\nIcmY\n", false},
		"another file":              {head, strings.ReplaceAll(head, "/f", "/g"), false},
		"not a patch":               {"x\n", "x\n", false},
		"a renamed file":            {"diff --git a/f b/g\n", "diff --git a/f b/g\n", false},
	} {
		if same(c.a, c.b) != c.want {
			t.Errorf("%s: wanted %v", name, c.want)
		}
	}
	// The names as git writes them.
	dir := t.TempDir()
	clone, tree := filepath.Join(dir, "clone"), filepath.Join(dir, "work", "tree")
	os.MkdirAll(tree, 0o700)
	os.MkdirAll(clone, 0o700)
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "one"}} {
		if _, err := patch.Git(t.Context(), clone, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"a b/c b/d", "tab\there", "ä\"q\".md"}
	for _, f := range want {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(tree, f)), 0o700), os.WriteFile(filepath.Join(tree, f), []byte("x\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := patch.Diff(t.Context(), clone, tree)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := touched(p)
	if names := slices.Sorted(maps.Keys(got)); !ok || !slices.Equal(names, want) || got[want[0]] != "new file mode 100600\n+x\n" && got[want[0]] != "new file mode 100644\n+x\n" {
		t.Errorf("%v %q", ok, got)
	}
}
