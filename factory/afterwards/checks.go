package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/factory/scratch"
)

// This file looks at the target branch after a merge when no targets are set. It follows the checks of
// the merged commit and only records what it saw. A revert stays the decision of a person.

// CommitLog is an optional method of a forge: the end of the log of the checks that failed.
type CommitLog interface {
	CommitLog(ctx context.Context, repo, commit string) (string, error)
}

// Watched is how long the factory follows the checks of a merged commit.
const Watched = 7 * 24 * time.Hour

// noTargets returns the provider when it is the one that is built in, and nil when nobody wants this look.
func (l *look) noTargets(route int) (*builtin, error) {
	if !l.Config.Feature("after_merge").On {
		return nil, nil
	}
	w, ok, err := ports.One[Watcher](l.RouteEnv(route), "after_merge")
	if err != nil || !ok {
		return nil, err
	}
	b, _ := w.(*builtin) // a program of the owner is asked about targets only
	return b, nil
}

// landed lists the merged requests of a job whose checks have no final answer yet.
func (l *look) landed(f *facts, all []request) (out []request) {
	targets, err := targetsOf(l.Config.Feature("after_merge"))
	if err != nil || !l.Config.Feature("after_merge").On || len(f.back()) > 0 {
		return nil // proofmill after-merge tells the mistake in the targets
	}
	for _, q := range all {
		old, seen := f.after[q.repo]
		final := old.State == "healthy" || old.State == "unchecked" || seen && old.Commit == "" // the last is a look with targets
		if f.state[q.url].State == "merged" && len(targets[q.repo]) == 0 && !final && !(seen && f.late(q)) && !l.fresh(checksOf(q.url)) {
			out = append(out, q)
		}
	}
	return out
}

// checksOf is the name under which the question about the checks is remembered.
func checksOf(url string) string { return "after " + url }

// late says that nobody waits for the checks of this request any more.
func (f *facts) late(q request) bool {
	at := f.state[q.url].MergedAt
	if at.IsZero() { // the forge does not say it
		at = f.ended
	}
	return time.Since(at) > Watched
}

// checks asks once for the checks of a merged commit and records news.
func (l *look) checks(ctx context.Context, b *builtin, asks *remembering, route int, key string, q request, f *facts) error {
	forge := asks.Forge
	x := Seen{Job: key, Repo: q.repo}
	old := f.after[q.repo]
	_, _, secrets := forge.Remote(q.repo)
	record := func(state, reason string) error {
		x.State, x.Reason = state, reason
		if old.State == state {
			return nil
		}
		f.after[q.repo] = x
		return l.Record("after."+state, key, x)
	}
	name := checksOf(q.url)
	lands, can := forge.(Landed)
	ci, tells := forge.(CommitCI)
	if !can || !tells {
		return record("unchecked", "this forge cannot tell the checks of a merged commit")
	}
	land, err := lands.Landed(ctx, q.repo, q.id)
	state := ""
	if err == nil && !sha.MatchString(land.Commit) {
		return record("unchecked", "the forge does not say which commit the merge made")
	}
	if err == nil {
		x.Commit = land.Commit
		state, x.Link, err = ci.CommitCI(ctx, q.repo, x.Commit)
	}
	if err != nil {
		l.asked[name] = Asked{At: l.asked[name].At, Problem: short(err, secrets)}
		if f.late(q) && denied(err) {
			return record("unchecked", "the checks of the merged commit could not be read: "+short(err, secrets))
		}
		asks.down = !denied(err) // the others of this forge wait for the next look
		return err
	}
	l.asked[name] = Asked{At: time.Now().UTC()}
	mend := func() error {
		if !l.Config.Routes[route].RepairsMain() {
			return nil
		}
		return l.mend(ctx, forge, key, q, x.Commit, x.Link, f, func(why string) error { return record("healthy", why) })
	}
	// The CI of a branch often cancels the run of a commit when a newer one arrives. A run that still goes gets
	// time first, because its own failure counts.
	since := b.now().Sub(land.At)
	if old.State == "" && (state == "none" && since >= b.settle || state == "pending" && since >= max(newer, b.settle)) {
		tip, link, err := l.newerPassed(ctx, b, forge, ci, l.Config.Routes[route].To.Connection, q.repo, x.Commit)
		if err != nil && !f.late(q) { // after 7 days the answer is "unchecked", also when the branch cannot be read
			return err
		}
		if err == nil && tip != "" {
			x.Link = link
			return record("healthy", "the checks pass on a newer commit of the target branch, "+tip[:12])
		}
	}
	switch {
	case state == "passed" && !b.now().Before(land.At.Add(b.settle)): // a slow check may still begin before that
		return record("healthy", map[bool]string{true: "a check failed once and passed when it ran again"}[old.State == "broken"])
	case state == "failed" && old.State == "": // the log and the commit before are asked for once
		x.Log = failures(ctx, forge, q.repo, x.Commit, secrets)
		if x.Before = l.stateBefore(ctx, forge, ci, key, q); x.Before == "failed" {
			return record("unclear", "the checks of the target branch failed before this merge too, so they do not say whether this change broke something")
		}
		if err := record("broken", "the checks of the merged commit failed on the target branch"); err != nil {
			return err
		}
		return mend()
	case old.State == "broken" && (state == "failed" || state == "none"):
		return mend()
	case old.State == "" && f.late(q) && state == "none":
		return record("unchecked", "no check finished for the merged commit on the target branch")
	case old.State == "" && f.late(q):
		return record("unchecked", "the checks of the merged commit did not finish within 7 days")
	}
	return nil // a rerun that is under way, or was cancelled, takes nothing back
}

// newerPassed returns the newest commit of the target branch and the address of its checks, when they have passed
// for the time to settle and the commit contains the merged one. Otherwise it returns "", which says nothing about
// the merge.
func (l *look) newerPassed(ctx context.Context, b *builtin, forge ports.Forge, ci CommitCI, connection, repo, commit string) (tip, link string, err error) {
	if tip, err = l.tip(ctx, forge, repo); err != nil || tip == commit {
		return "", "", err
	}
	state, link, err := ci.CommitCI(ctx, repo, tip)
	if err != nil {
		return "", "", err
	}
	if long, err := l.passedLong(b, connection+" "+repo, tip, state == "passed"); err != nil || !long {
		return "", "", err
	}
	base, err := forge.Base(ctx, repo)
	if err != nil {
		return "", "", err
	}
	tmp, remove, err := scratch.Dir("proofmill-after-")
	if err != nil {
		return "", "", err
	}
	defer remove()
	remote, env, _ := forge.Remote(repo)
	if _, err := git(ctx, tmp, env, nil, "clone", "--quiet", "--bare", "--no-tags", "--single-branch", "--branch", base, "--", remote, tmp); err != nil {
		return "", "", err
	}
	// It fails too when the clone does not know one of the commits, for example after a force push.
	if _, err := git(ctx, tmp, nil, nil, "merge-base", "--is-ancestor", commit, tip); err != nil {
		return "", "", ctx.Err()
	}
	return tip, link, nil
}

func tipsFile(data string) string { return filepath.Join(data, "tips.json") }

// passedLong reports whether the checks of the newest commit of a target branch have passed for the time to settle,
// because a slow check may begin after a fast one passed. No forge tells when a commit arrived on the branch, so
// the time counts from the first look that saw them pass. Another commit, or checks that do not pass, start it
// again. It has its own file, because unlock forgets the commits in asked.json. The lock of the look guards both.
func (l *look) passedLong(b *builtin, branch, tip string, passed bool) (bool, error) {
	file, tips := tipsFile(l.Data), map[string]Asked{}
	if raw, err := os.ReadFile(file); err == nil && json.Unmarshal(raw, &tips) != nil || tips == nil {
		tips = map[string]Asked{} // the time starts again
	}
	a, known := tips[branch]
	if !passed {
		if !known {
			return false, nil
		}
		delete(tips, branch)
		return false, ledger.Replace(file, tips)
	}
	if a.Commit != tip {
		a = Asked{At: b.now().UTC(), Commit: tip}
		tips[branch] = a
		if err := ledger.Replace(file, tips); err != nil {
			return false, err
		}
	}
	return b.now().Sub(a.At) >= b.settle, nil
}

var refusal = regexp.MustCompile(`\b(403|404|410) `)

// denied tells an answer that will stay the same from a forge that is away or busy now.
func denied(err error) bool {
	return errors.Is(err, ports.ErrNotFound) || refusal.MatchString(err.Error()) && !slower.MatchString(err.Error())
}

var slower = regexp.MustCompile(`(?i)rate limit|slow down|too many requests`)

// failures returns the end of the log of the failed checks, fit for the audit log.
func failures(ctx context.Context, forge ports.Forge, repo, commit string, secrets []string) string {
	x, ok := forge.(CommitLog)
	if !ok {
		return ""
	}
	log, err := x.CommitLog(ctx, repo, commit)
	if err != nil {
		return "[the log cannot be read: " + short(err, secrets) + "]"
	}
	if kind := patch.FindSecret([]byte(log), secrets); kind != "" {
		return "[text withheld: it contains a " + kind + "]"
	}
	if len(log) > 4000 {
		log = "[cut] " + strings.ToValidUTF8(log[len(log)-4000:], "")
	}
	return strings.TrimSpace(log)
}

// stateBefore returns the checks of the commit that the target branch had before the merge, or
// "unknown". It needs a clone, because a rebase can bring several commits.
func (l *look) stateBefore(ctx context.Context, forge ports.Forge, ci CommitCI, key string, q request) string {
	tmp, remove, err := scratch.Dir("proofmill-after-")
	if err != nil {
		return "unknown"
	}
	defer remove()
	m, err := locate(ctx, forge, key, q, tmp)
	if err != nil {
		return "unknown"
	}
	before, err := git(ctx, m.dir, nil, nil, "rev-parse", "--verify", m.commits[len(m.commits)-1]+"^1")
	if err != nil {
		return "unknown"
	}
	state, _, err := ci.CommitCI(ctx, q.repo, before)
	if err != nil {
		return "unknown"
	}
	return state
}

// afterChecks looks at every merged request of a job that still needs it.
func (l *look) afterChecks(ctx context.Context, route int, forge *remembering, key string, all []request, f *facts) error {
	var errs []error
	var b *builtin
	for _, q := range l.landed(f, all) {
		if forge.down || forge.late.times > 1 {
			break
		}
		if _, now := forge.got[q.repo+" "+q.id]; now {
			continue // the merge is news. Its checks have hardly begun, and the next look asks for them
		}
		if b == nil {
			var err error
			if b, err = l.noTargets(route); err != nil || b == nil {
				return err
			}
		}
		errs = append(errs, l.checks(ctx, b, forge, route, key, q, f))
	}
	return errors.Join(errs...)
}

func (f *facts) saw(detail json.RawMessage, state string) {
	var x Seen
	if json.Unmarshal(detail, &x) == nil {
		x.State = state
		f.after[x.Repo] = x
	}
}
