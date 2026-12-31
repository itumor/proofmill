package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/order"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/factory/scratch"
)

// solved is the state of a job whose ticket another merge fulfilled. No writer ran, and the ticket is closed.
const solved = "solved"

// comparison is the detail of a record with the action comparedAction.
type comparison struct {
	Plan   string         `json:"plan_sha256"`
	By     []order.Twin   `json:"by"` // whose merges count
	Result string         `json:"result"`
	Reason string         `json:"reason,omitempty"`
	Repos  []comparedRepo `json:"repos,omitempty"`
}

// comparedRepo is the part of one repo of the plan.
type comparedRepo struct {
	Repo     string           `json:"repo"`
	Requests []string         `json:"requests"` // that solved it
	Before   string           `json:"before"`   // the commit before the first of them
	Now      string           `json:"now"`      // the newest commit of the target branch
	Checks   []ports.Compared `json:"checks"`
}

const comparedAction = "solved"

// What a comparison found.
const (
	isProof   = "proof"    // every check passes now, and at least one failed before
	isFailing = "failing"  // a check fails now, so something is left to do
	noProof   = "no proof" // every check passes now, and none failed before
	isUnclear = "unclear"  // the two states cannot be compared
	isKept    = "kept"     // there is a proof, and a person or gitleaks keeps the ticket open
)

// solvedBefore closes the ticket when the merge of another one that wants the same thing did its work. An empty state
// means that the job goes on. other says that the planner may make another plan.
func (j *job) solvedBefore(ctx context.Context, other bool) (string, error) {
	closer, can := j.Intake.(ports.Closer)
	// The factory itself writes the ticket of an update and of a first test, so nobody else wants the same.
	if !j.route.Orchestrate || !j.closes || !can || j.update != nil || isBaseline(j.ticket.Key) || j.left != nil && j.left.byDrain() {
		return "", nil
	}
	var solver ports.Solver
	for _, c := range j.tests {
		if s, ok := c.(ports.Solver); ok && solver == nil {
			solver = s
		}
	}
	if solver == nil {
		return "", nil
	}
	recs, err := j.log.Records()
	if err != nil {
		return "failed", err
	}
	twins, err := order.Twins(recs, j.cfg, time.Now(), j.ticket.Key, j.ticket.Labels)
	if err != nil {
		return "failed", err
	}
	if len(twins) == 0 {
		return "", nil
	}
	found := j.compared(recs, twins)
	if found == nil {
		mine := false
		if err := j.attempt(ctx, "build", func() (err error) { mine, err = j.has(ctx); return }); err != nil {
			return "failed", err
		} else if mine {
			return "", nil
		}
		if err := j.free(); err != nil {
			return "failed", err
		}
		j.goesOn()
		found = &comparison{Plan: ledger.Print(j.plan), By: twins}
		if err := j.compareStates(ctx, closer, solver, found); err != nil {
			return "failed", err
		}
		if err := j.record(comparedAction, j.ticket.Key, found); err != nil {
			return "failed", err
		}
	}
	switch {
	case found.Result == isFailing && other:
		return replan, outdated{found.Reason}
	case found.Result == isProof:
		return j.closeSolved(ctx, closer, found, twins)
	}
	return "", nil
}

// compared returns the last comparison of this plan with the same merges, or nil. A proof with which the ticket was
// closed is used up: a person who opened the ticket again wants more than the checks say.
func (j *job) compared(recs []audit.Record, twins []order.Twin) (last *comparison) {
	want := ledger.Print(ledger.Print(j.plan), twins)
	for _, r := range recs {
		if r.Job != j.ticket.Key {
			continue
		}
		switch r.Action {
		case comparedAction:
			var c comparison
			if json.Unmarshal(r.Detail, &c) == nil && ledger.Print(c.Plan, c.By) == want {
				last = &c
			}
		case "job." + solved:
			if last != nil {
				last.Result = isKept
			}
		}
	}
	return last
}

// errUnclear says that nobody can tell which commit came before a merge. The job goes on without a comparison.
type errUnclear struct{ error }

// compareStates runs the checks of the plan and puts into c what they say.
func (j *job) compareStates(ctx context.Context, closer ports.Closer, solver ports.Solver, c *comparison) error {
	unclear := func(err error) error {
		c.Result, c.Reason = isUnclear, j.withheld(err.Error())
		return nil
	}
	if err := j.attempt(ctx, "start", func() error { return closer.Closable(ctx) }); ctx.Err() != nil || errors.As(err, new(drain)) {
		return err
	} else if err != nil {
		return unclear(err)
	}
	w, err := j.worker()
	if err != nil {
		return unclear(err)
	}
	dir, remove, err := scratch.Dir("proofmill-solved-")
	if err != nil {
		return err
	}
	defer remove()
	var units []*unit
	for i, change := range j.plan.Changes { // all of them first, because the checks take longer
		u := &unit{repo: change.Repo, clone: filepath.Join(dir, fmt.Sprintf("clone-%d", i))}
		r, err := j.states(ctx, dir, u, c.By)
		if errors.As(err, new(errUnclear)) {
			return unclear(err)
		} else if err != nil {
			return err
		}
		units, c.Repos = append(units, u), append(c.Repos, r)
	}
	if err := j.wake(ctx); err != nil {
		return err
	}
	c.Result = noProof
	for i, u := range units {
		r := &c.Repos[i]
		if err := j.attempt(ctx, "checks", func() (err error) {
			r.Checks, err = solver.Solved(ctx, j.checkIn(u, w), r.Before)
			return err
		}); err != nil {
			return err
		}
		for _, k := range r.Checks {
			switch {
			case k.Now == ports.Failed:
				c.Result, c.Reason = isFailing, j.withheld(fmt.Sprintf("the merge of %s did not solve all of it: the check %q still fails", keysOf(c.By), k.Check))
				return nil
			case k.Now != ports.Passed:
				return unclear(fmt.Errorf("the check %q ran out of time or memory", k.Check))
			case k.Before == ports.Failed:
				c.Result = isProof
			}
		}
	}
	return nil
}

func keysOf(twins []order.Twin) string {
	var keys []string
	for _, t := range twins {
		keys = append(keys, t.Key)
	}
	return strings.Join(keys, " and ")
}

// states clones the repo of u and finds the newest commit of its target branch and the one before the first merge.
func (j *job) states(ctx context.Context, dir string, u *unit, twins []order.Twin) (r comparedRepo, err error) {
	r.Repo = u.repo
	forge, ok := j.forge.(interface {
		Landed(ctx context.Context, repo, id string) (ports.Landing, error)
	})
	if !ok {
		return r, errUnclear{errors.New("the forge does not say how a request was merged")}
	}
	if err := j.attempt(ctx, "build", func() (err error) { u.base, err = j.forge.Base(ctx, u.repo); return }); err != nil {
		return r, err
	}
	u.url, u.env, u.secrets = j.forge.Remote(u.repo)
	if err := j.attempt(ctx, "build", func() error { // git removes what a failed clone left
		_, err := patch.Git(ctx, dir, u.env, nil, "clone", "--quiet", "--single-branch", "--no-tags", "--branch", u.base, "--", u.url, u.clone)
		return err
	}); err != nil {
		return r, err
	}
	if r.Now, err = u.line(ctx, "rev-parse", "HEAD"); err != nil {
		return r, err
	}
	for _, t := range twins {
		var q ports.Request
		var l ports.Landing
		err := j.attempt(ctx, "build", func() (err error) {
			if q, err = j.forge.Find(ctx, u.repo, u.base, branchOf(t.Key)); err == nil {
				l, err = forge.Landed(ctx, u.repo, q.ID)
			}
			return err
		})
		if ctx.Err() != nil || errors.As(err, new(drain)) {
			return r, err
		} else if err != nil {
			return r, errUnclear{fmt.Errorf("the forge does not say how the request of %s in %s was merged: %w", t.Key, u.repo, err)}
		}
		before, err := u.before(ctx, q, l, branchOf(t.Key))
		if err != nil {
			return r, err
		} else if before == "" {
			return r, errUnclear{fmt.Errorf("nobody can tell which commit of %s came before the merge of %s", u.repo, t.Key)}
		}
		r.Requests = append(r.Requests, q.URL)
		if r.Before == "" || u.follows(ctx, r.Before, before) {
			r.Before = before
		}
	}
	return r, nil
}

func (u *unit) line(ctx context.Context, args ...string) (string, error) {
	b, err := patch.Git(ctx, u.clone, nil, nil, args...)
	return strings.TrimSpace(string(b)), err
}

// follows reports whether commit came after old, or is the same.
func (u *unit) follows(ctx context.Context, commit, old string) bool {
	_, err := u.line(ctx, "merge-base", "--is-ancestor", old, commit)
	return err == nil
}

var fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// before returns the commit on which the target branch stood before a merge, or "" when nobody can tell. When the
// commits of a rebase cannot be counted it is the one before the last of them: a check that failed there and passes
// now is still a proof.
func (u *unit) before(ctx context.Context, q ports.Request, l ports.Landing, branch string) (string, error) {
	if l.State != "merged" || !fullCommit.MatchString(l.Commit) || !u.follows(ctx, "HEAD", l.Commit) { // the branch may have been rewritten since
		return "", ctx.Err()
	}
	// After a fast-forward the branch has the commits of the request themselves.
	if l.Commit == l.Head && fullCommit.MatchString(l.Base) && l.Base != l.Commit && u.follows(ctx, l.Commit, l.Base) {
		return l.Base, nil
	}
	line, err := u.line(ctx, "rev-list", "--parents", "-n", "1", l.Commit)
	if err != nil {
		return "", err
	}
	first := strings.Fields(line)[1:]
	if len(first) == 0 {
		return "", nil
	}
	if len(first) > 1 || l.Commit == l.Head {
		return first[0], nil
	}
	const head = "refs/" + proofmill.Name + "/head"
	if !slices.ContainsFunc([]string{"refs/pull/" + q.ID + "/head", "refs/merge-requests/" + q.ID + "/head", "refs/heads/" + branch}, func(ref string) bool {
		_, err := patch.Git(ctx, u.clone, u.env, nil, "fetch", "--quiet", "--no-tags", u.url, "+"+ref+":"+head)
		return err == nil
	}) {
		return first[0], ctx.Err()
	}
	// A rebase makes new commits with the old subjects and dates of the author. A squash is one new commit.
	of, err := u.line(ctx, "log", "--format=%at %s", head, "--not", l.Commit)
	if err != nil {
		return "", err
	}
	mine := strings.Split(of, "\n")
	on, err := u.line(ctx, "log", "--first-parent", "-n", fmt.Sprint(len(mine)), "--format=%P\t%at %s", l.Commit)
	if err != nil {
		return "", err
	}
	before := first[0]
	for _, c := range strings.Split(on, "\n") {
		parents, what, _ := strings.Cut(c, "\t")
		if p := strings.Fields(parents); len(p) != 1 || !slices.Contains(mine, what) {
			break
		} else {
			before = p[0]
		}
	}
	return before, nil
}

// closeSolved closes the ticket with the proof in c. When the tracker does not do it, a later run tries it again with
// the same proof. An empty state means that somebody changed the ticket, so the job goes on.
func (j *job) closeSolved(ctx context.Context, closer ports.Closer, c *comparison, twins []order.Twin) (string, error) {
	if err := j.free(); err != nil {
		return "failed", err
	}
	kept, text := "", c.comment(j.ticket)
	if kind := patch.FindSecret([]byte(text), j.known()); kind != "" {
		kept = "the comment contains a " + kind + ", so it was not sent"
	} else if err := j.attempt(ctx, "start", func() error {
		return j.scan.Texts(ctx, outgoing.Target{}, outgoing.Text{What: "the comment on the ticket", Text: text})
	}); outgoing.Is(err) != nil {
		kept = "gitleaks finds a secret in the comment, so it was not sent: " + outgoing.Is(err).List()
	} else if err != nil {
		return "failed", err
	}
	if kept == "" {
		e := ports.Ended{Ticket: j.ticket, Since: twins[len(twins)-1].Merged, Comment: text, First: true}
		if err := j.attempt(ctx, "start", func() (err error) { kept, err = closer.Close(ctx, e); return }); errors.Is(err, ports.ErrOtherTicket) {
			kept = err.Error()
		} else if err != nil {
			return "failed", fmt.Errorf("%s solved this ticket already, but the tracker does not close it: %w", keysOf(c.By), err)
		}
	}
	if kept != "" {
		c.Result, c.Reason = isKept, j.withheld(kept)
		if err := j.record(comparedAction, j.ticket.Key, c); err != nil {
			return "failed", err
		}
		return "", nil
	}
	j.open = true // the ledger must not keep it: a person may open the ticket again
	return solved, fmt.Errorf("%s solved it already: %s", keysOf(c.By), strings.Join(c.requests(), ", "))
}

func (c *comparison) requests() (urls []string) {
	for _, r := range c.Repos {
		urls = append(urls, r.Requests...)
	}
	return urls
}

// comment is what the ticket says about its end. The first line tells it from all others, see ports.Ended.
func (c *comparison) comment(t contract.Ticket) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: the merge of %s solved this ticket already, so job %s ends without a change of its own.\n\n%s\n",
		proofmill.Name, keysOf(c.By), t.Key, strings.Join(c.requests(), "\n"))
	for _, r := range c.Repos {
		fmt.Fprintf(&b, "\nThe acceptance checks of the plan in %s, on %s before that merge and on %s now:\n\n", r.Repo, r.Before[:12], r.Now[:12])
		for _, k := range r.Checks {
			fmt.Fprintf(&b, "- %s: %s before, %s now", Inert(oneLine(Visible(k.Check))), k.Before, k.Now)
			if k.Before != ports.Failed {
				b.WriteString(", so it is no proof")
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\nWhen something is still missing, open the ticket again and give it back its first status. Then the factory works on it.")
	return b.String()
}
