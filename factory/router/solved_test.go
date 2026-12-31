package router

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// couple is a crew whose tracker can close a ticket and whose forge says how it merged a request. T-2 wants the
// same thing as T-1. The checks of its plan really run on the two commits.
type couple struct {
	*crew
	checks map[string][]string // the commands of the plan, by ticket
	given  bool                // the plan stands in the ticket
	stays  bool                // the route may not close a ticket
	landed map[string]ports.Landing
	refuse error  // of the tracker
	kept   string // what a person did

	ran    int // comparisons
	closed []ports.Ended
}

func newCouple(t *testing.T, checks ...string) *couple {
	w := &couple{crew: newCrew(t, map[string]string{"T-1": "x.go", "T-2": "y.go"}), checks: map[string][]string{"T-1": {"true"}, "T-2": checks}, landed: map[string]ports.Landing{}}
	w.labels["T-2"] = "same:T-1"
	return w
}

func (w *couple) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, u, err := w.crew.Plan(ctx, in)
	p.AcceptanceChecks = nil
	for _, c := range w.checks[in.Ticket.Key] {
		p.AcceptanceChecks = append(p.AcceptanceChecks, contract.Check{Name: "run " + c, Command: c})
	}
	return p, u, err
}

func (w *couple) Close(_ context.Context, e ports.Ended) (string, error) {
	if w.refuse != nil || w.kept != "" {
		return w.kept, w.refuse
	}
	w.closed = append(w.closed, e)
	return "", nil
}
func (*couple) Reopen(context.Context, ports.Ended) (string, error) { return "", nil }
func (*couple) Closable(context.Context) error                      { return nil }

func (w *couple) Landed(_ context.Context, _, id string) (ports.Landing, error) {
	return w.landed[id], nil
}

func (w *couple) Solved(_ context.Context, in ports.CheckIn, before string) (out []ports.Compared, err error) {
	w.ran++
	end := func(commit, command string) string {
		dir := filepath.Join(w.t.TempDir(), "tree")
		git(w.t, in.Clone, "worktree", "add", "-q", "--detach", dir, commit)
		c := exec.Command("sh", "-c", command)
		if c.Dir = dir; c.Run() != nil {
			return ports.Failed
		}
		return ports.Passed
	}
	for _, k := range in.Plan.AcceptanceChecks {
		out = append(out, ports.Compared{Check: k.Name, Before: end(before, k.Command), Now: end("HEAD", k.Command)})
	}
	return out, nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// want is one look at a ticket, as after a restart.
func (w *couple) want(key, want string) {
	w.t.Helper()
	book, err := ledger.Open(filepath.Join(w.dir, "route"))
	if err != nil {
		w.t.Fatal(err)
	}
	r := &Router{cfg: w.cfg, log: w.log, actor: "test", Intake: w, planner: w, gates: yes{}, forge: w, ledger: book, models: w,
		writer: hand{crew: w.crew}, checks: []ports.Check{w}, tests: []ports.Check{w}, data: w.dir, Trace: w.dir, closes: !w.stays}
	r.route.To.Repos, r.route.Orchestrate = []string{"a/app"}, !w.off
	r.Do(w.t.Context(), domain.Issue{Identifier: key})
	got := r.Results()[0]
	if s := strings.TrimSpace(got.State + " " + got.Reason); s != want {
		w.t.Errorf("%s: %q, wanted %q", key, s, want)
	}
}

func (w *couple) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, _, err := w.crew.Ticket(ctx, i)
	if !w.given || i.Identifier != "T-2" {
		return t, nil, err
	}
	p, _, err := w.Plan(ctx, ports.PlanIn{Ticket: t})
	return t, &p, err
}

// merges puts the change of a ticket on the target branch, as the forge would.
func (w *couple) merges(key string) {
	w.t.Helper()
	dir := filepath.Join(w.t.TempDir(), "work")
	git(w.t, w.dir, "clone", "-q", w.repo, dir)
	head := git(w.t, dir, "rev-parse", "origin/proofmill/"+key)
	git(w.t, dir, "merge", "-q", "--no-ff", "-m", "merge "+key, head)
	git(w.t, dir, "push", "-q", "origin", "main")
	w.landed[key] = ports.Landing{State: "merged", Commit: git(w.t, dir, "rev-parse", "HEAD"), Head: head}
	w.ends(key, "merged")
}

func (w *couple) wrote2(want bool) {
	w.t.Helper()
	if slices.Contains(w.wrote, "T-2") != want {
		w.t.Errorf("the writers of %v ran", w.wrote)
	}
}

// last is the newest comparison in the log, and how many there are.
func (w *couple) last() (c comparison, n int) {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Job == "T-2" && r.Action == comparedAction {
			c, n = comparison{}, n+1
			if err := json.Unmarshal(r.Detail, &c); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	return c, n
}

const (
	bothSame = "waiting waits for T-1: label same:T-1 (orchestrate)"
	byT1     = "solved T-1 solved it already: https://forge.example/T-1"
	hasX     = "grep -q T-1 x.go"
)

func TestSolvedTicketIsClosedWithProof(t *testing.T) {
	w := newCouple(t, hasX, "true")
	w.want("T-1", "opened")
	w.want("T-2", bothSame)
	w.want("T-2", bothSame)
	if w.ran != 0 {
		t.Error("the checks ran before the merge")
	}
	w.merges("T-1")
	w.want("T-2", byT1)
	w.wrote2(false)
	w.planned("T-2", 1)
	if len(w.closed) != 1 {
		t.Fatalf("closed %d times", len(w.closed))
	}
	e := w.closed[0]
	for _, part := range []string{"the merge of T-1 solved", "https://forge.example/T-1", "run " + hasX + ": failed before, passed now\n", "run true: passed before, passed now, so it is no proof\n"} {
		if !strings.Contains(e.Comment, part) {
			t.Errorf("the comment does not say %q: %s", part, e.Comment)
		}
	}
	if !e.First || e.Ticket.Key != "T-2" || e.Since.IsZero() || !strings.Contains(strings.SplitN(e.Comment, "\n", 2)[0], "job T-2") {
		t.Errorf("%+v", e)
	}
	c, n := w.last()
	if n != 1 || c.Result != isProof || len(c.By) != 1 || c.By[0].Key != "T-1" || len(c.Repos) != 1 || len(c.Repos[0].Checks) != 2 || c.Repos[0].Before == c.Repos[0].Now {
		t.Errorf("%d records, the last is %+v", n, c)
	}
	if a := w.actions("T-2"); slices.Contains(a, "gate.plan") || a[len(a)-1] != "job.solved" {
		t.Errorf("the log says %v", a)
	}

	// A person opens the ticket again, and then it is work like any other.
	w.want("T-2", "opened")
	if w.wrote2(true); w.ran != 1 || len(w.closed) != 1 {
		t.Errorf("%d comparisons, closed %d times", w.ran, len(w.closed))
	}
}

func TestSolvedInPartIsNotClosed(t *testing.T) {
	w := newCouple(t, hasX, "test -e y.go")
	w.want("T-1", "opened")
	w.want("T-2", bothSame)
	w.merges("T-1")
	w.want("T-2", "opened")
	w.planned("T-2", 2)
	w.wrote2(true)
	if c, n := w.last(); n != 1 || c.Result != isFailing || len(w.closed) != 0 || w.ran != 1 {
		t.Errorf("%d records, the last is %+v, closed %d times", n, c, len(w.closed))
	}
	if !slices.Contains(w.actions("T-2"), "replan") {
		t.Error("no new plan")
	}

	// A plan of a person stays.
	w = newCouple(t, "test -e y.go")
	w.given = true
	w.want("T-1", "opened")
	w.want("T-2", bothSame)
	w.merges("T-1")
	w.want("T-2", "opened")
	if slices.Contains(w.actions("T-2"), "replan") || len(w.closed) != 0 {
		t.Error("the plan of a person was dropped, or the ticket closed")
	}
}

func TestSolvedBeforeTheMergeClosesNothing(t *testing.T) {
	w := newCouple(t, "true", "test -e .gitea/workflows/ci.yml")
	w.labels["T-2"] = "same:T-1 after:T-9"
	const waits = "waiting waits for T-9: label after:T-9, unknown: the log has no such ticket; waits for T-1: label same:T-1, so a person has to look (orchestrate)"
	w.want("T-1", "opened")
	w.want("T-2", waits)
	w.merges("T-1")
	const still = "waiting waits for T-9: label after:T-9, unknown: the log has no such ticket, so a person has to look (orchestrate)"
	w.want("T-2", still)
	size := w.size()
	w.want("T-2", still) // the same plan and the same merge are compared once, and a look is no event
	if c, n := w.last(); n != 1 || c.Result != noProof || w.ran != 1 || w.size() != size {
		t.Errorf("%d records, the last is %+v, %d comparisons, %d new records", n, c, w.ran, w.size()-size)
	}
	w.labels["T-2"] = "same:T-1"
	w.want("T-2", "opened")
	w.planned("T-2", 1)
	if w.wrote2(true); len(w.closed) != 0 {
		t.Error("closed")
	}
}

func TestSolvedProofIsUsedAgain(t *testing.T) {
	w := newCouple(t, hasX)
	w.want("T-1", "opened")
	w.want("T-2", bothSame)
	w.merges("T-1")
	w.refuse = ports.Final(errors.New("the tracker is away"))
	const away = "failed T-1 solved this ticket already, but the tracker does not close it: the tracker is away"
	w.want("T-2", away)
	w.want("T-2", away)
	w.refuse = nil
	w.want("T-2", byT1)
	if w.wrote2(false); w.ran != 1 || len(w.closed) != 1 {
		t.Errorf("%d comparisons, closed %d times", w.ran, len(w.closed))
	}
}

func TestSolvedClosesNothingWithoutASureAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(*couple)
		ran    int
		result string
	}{
		"control":                      {func(*couple) {}, 1, isProof},
		"a person changed the ticket":  {func(w *couple) { w.kept = "somebody moved it" }, 1, isKept},
		"another ticket":               {func(w *couple) { w.refuse = ports.ErrOtherTicket }, 1, isKept},
		"the forge does not say it":    {func(w *couple) { w.landed["T-1"] = ports.Landing{State: "merged"} }, 0, isUnclear},
		"the branch was rewritten":     {func(w *couple) { w.landed["T-1"] = ports.Landing{State: "merged", Commit: strings.Repeat("a", 40)} }, 0, isUnclear},
		"the route closes no ticket":   {func(w *couple) { w.stays = true }, 0, ""},
		"the route has no orchestrate": {func(w *couple) { w.off = true }, 0, ""},
		"nobody wants the same":        {func(w *couple) { w.labels["T-2"] = "" }, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCouple(t, hasX)
			w.want("T-1", "opened")
			w.want("T-2", bothSame)
			w.merges("T-1")
			if c.set(w); c.result == isProof {
				w.want("T-2", byT1)
			} else {
				w.want("T-2", "opened")
			}
			if got, _ := w.last(); got.Result != c.result || w.ran != c.ran || (len(w.closed) == 1) != (c.result == isProof) {
				t.Errorf("%+v after %d comparisons, closed %d times", got, w.ran, len(w.closed))
			}
		})
	}
}

func TestSolvedFindsTheCommitBefore(t *testing.T) {
	for name, c := range map[string]struct {
		merge func(work func(...string) string) (commit string)
		base  bool // whether the forge names it
		lost  bool // the forge does not show the commits of the request any more
		want  string
	}{
		"a merge commit": {merge: func(g func(...string) string) string {
			g("merge", "-q", "--no-ff", "-m", "m", "work")
			return g("rev-parse", "HEAD")
		}, want: "tip"},
		"a squash": {merge: func(g func(...string) string) string {
			g("merge", "-q", "--squash", "work")
			g("commit", "-q", "-m", "all of it")
			return g("rev-parse", "HEAD")
		}, want: "tip"},
		"a rebase": {merge: func(g func(...string) string) string {
			g("cherry-pick", "start..work")
			return g("rev-parse", "HEAD")
		}, want: "tip"},
		"a rebase, and the commits are gone": {merge: func(g func(...string) string) string {
			g("cherry-pick", "start..work")
			return g("rev-parse", "HEAD")
		}, lost: true, want: "tip~-1"},
		"a fast-forward": {merge: func(g func(...string) string) string {
			g("reset", "-q", "--hard", "work")
			return g("rev-parse", "HEAD")
		}, base: true, want: "start"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			g := func(args ...string) string { t.Helper(); return git(t, dir, args...) }
			commit := func(name string) { g("commit", "-q", "--allow-empty", "-m", name) }
			write := func(name string) {
				if out, err := exec.Command("sh", "-c", "echo 1 > "+filepath.Join(dir, name)).CombinedOutput(); err != nil {
					t.Fatal(string(out))
				}
				g("add", "-A")
				commit("write " + name)
			}
			g("init", "-q", "-b", "main")
			write("old")
			g("tag", "start")
			g("checkout", "-q", "-b", "work")
			write("one")
			write("two")
			g("checkout", "-q", "main")
			write("other")
			g("tag", "tip")
			l := ports.Landing{State: "merged", Head: g("rev-parse", "work"), Commit: c.merge(g)}
			if c.base {
				l.Base = g("rev-parse", "start")
			}
			want := g("rev-parse", strings.TrimSuffix(c.want, "~-1"))
			if c.lost { // the first of the two new commits
				want = g("rev-parse", l.Commit+"^")
				g("branch", "-q", "-D", "work")
			}
			write("later")
			clone := filepath.Join(t.TempDir(), "clone")
			git(t, dir, "clone", "-q", "--single-branch", "--no-tags", "--branch", "main", dir, clone)
			u := &unit{url: dir, clone: clone}
			got, err := u.before(t.Context(), ports.Request{ID: "1"}, l, "work")
			if err != nil || got != want {
				t.Errorf("%s %v, wanted %s", got, err, want)
			}
		})
	}
}
