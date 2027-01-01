package router

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/scratch"
)

// waiting is a conflict of a finished request that is noted and not solved, because a person has to merge the
// request anyway. The decision of that person is the record conflict.asked with the same head and base.
type waiting struct {
	Head  string   // the commit of the request
	Base  string   // the newest commit of the base branch when it was noted
	Files []string `json:",omitempty"` // that git cannot solve alone
	Extra bool     `json:",omitempty"` // the attempt beyond the tries of the job is used

	tries int  // of the job when Extra was set
	fresh bool // Extra was set in this run
}

// StartAgain records that who wants the merge conflicts of a job solved that wait for a person, and returns how many
// they are. The next look at the open requests takes them up. It does not ask whether who may start a job.
func StartAgain(log *audit.Log, c *config.Config, who, key string) (n int, err error) {
	recs, err := log.Records()
	if err != nil {
		return 0, err
	}
	for _, j := range results.Of(recs, c, time.Now()) {
		if j.Key != key {
			continue
		}
		for _, w := range j.Conflicts {
			if _, err := log.Append(who, "conflict.asked", key, Conflict{Repo: w.Repo, URL: w.Request, Head: w.Head, Base: w.Base, Files: w.Files}); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// has reports whether the log has an action about the conflict w in a repo of a job.
func (w *waiting) has(recs []audit.Record, action, key, repo string) bool {
	return slices.ContainsFunc(recs, func(r audit.Record) bool {
		var c Conflict
		return r.Action == action && r.Job == key && json.Unmarshal(r.Detail, &c) == nil && c.Repo == repo && c.Head == w.Head && c.Base == w.Base
	})
}

// undecided reports whether the conflict of u with this base waits for a person who has not decided yet.
func (r *Router) undecided(u boxUnit, key, base string, recs []audit.Record) bool {
	w := u.Waits
	return r.route.WaitsWithConflicts() && u.Person && w != nil && w.Head == u.Commit && w.Base == base && !w.has(recs, "conflict.asked", key, u.Repo)
}

// forPerson reports whether a later conflict of u waits for the person who has to merge it. d is what the gate said.
func (j *job) forPerson(u boxUnit, d ports.Decision) bool {
	if !j.route.WaitsWithConflicts() || !d.Person || u.Kept {
		return false
	}
	return u.Waits != nil || !slices.ContainsFunc(u.Evidence, func(e contract.Evidence) bool {
		return bars(e) || e.Name == forgeCI && e.Summary == "pending"
	})
}

// leaves notes the conflict of a request that only waits for a person, once for each head and base, and then says
// yes. It says no when the factory goes on: the gate left nothing to a person, the person wants it solved now, or
// clash has to find out that the branch or the target is not its own any more.
func (j *job) leaves(ctx context.Context, b *box, i int, mine *unit, id, url string) (bool, error) {
	u := &b.Units[i]
	j.granted = nil
	if !j.route.WaitsWithConflicts() || !u.Person {
		return false, nil
	}
	recs, err := j.log.Records()
	if err != nil {
		return false, err
	}
	if u.Waits != nil && u.Waits.Head == u.Commit && u.Waits.has(recs, "conflict.asked", j.ticket.Key, u.Repo) {
		j.granted = u.Waits
		return false, nil
	}
	if err := j.stays(ctx, u.Repo, u.Base, id); errors.Is(err, errMoved) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if there, err := j.tip(ctx, u.Repo, j.branch()); err != nil || there != u.Commit {
		return false, err
	}
	w, err := j.against(ctx, *u)
	if err != nil || w == nil {
		return false, err
	}
	if !w.has(recs, "conflict.waits", j.ticket.Key, u.Repo) {
		if err := j.record("conflict.waits", j.ticket.Key, Conflict{Repo: u.Repo, URL: url, Head: w.Head, Base: w.Base, Files: w.Files}); err != nil {
			return false, err
		}
	}
	u.Waits = w
	if mine != nil { // this commit is new, and its CI has said nothing yet
		u.Evidence = append(own(u.Evidence), contract.Evidence{Name: forgeCI, Result: "skipped", Summary: "not read, because the request has a merge conflict"})
	}
	why := "the merge conflict of " + url + " waits for the person who has to merge it, and will be solved when they decide"
	if len(w.Files) > 0 {
		why += ". In conflict: " + strings.Join(w.Files, ", ")
	}
	j.res.Reason = strings.TrimPrefix(j.res.Reason+"; ", "; ") + j.withheld(why)
	return true, j.store(b)
}

// against merges the newest base into the finished work of u, in a clone that is thrown away. It returns nil when
// the base has nothing new.
func (j *job) against(ctx context.Context, u boxUnit) (w *waiting, err error) {
	if j.tmp == "" {
		if j.tmp, j.remove, err = scratch.Dir("proofmill-job-"); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(j.tmp, "waits-")
	if err != nil {
		return nil, err
	}
	if err := os.CopyFS(filepath.Join(dir, ".git"), os.DirFS(filepath.Join(j.ledger.Outbox(j.ticket.Key), u.Git))); err != nil {
		return nil, err
	}
	c := &unit{repo: u.Repo, base: u.Base, clone: dir, pushed: u.Commit}
	c.url, c.env, c.secrets = j.forge.Remote(u.Repo)
	from, err := patch.Git(ctx, dir, nil, nil, "rev-parse", cmp.Or(u.From, "HEAD"))
	if err != nil {
		return nil, err
	}
	w = &waiting{Head: u.Commit}
	if w.Base, err = j.tipOfBase(ctx, c); err != nil || w.Base == strings.TrimSpace(string(from)) {
		return nil, err
	}
	_, sides, err := j.merge(ctx, c, strings.TrimSpace(string(from)), w.Base)
	if err != nil {
		return nil, err
	}
	for f := range sides {
		w.Files = append(w.Files, f)
	}
	slices.Sort(w.Files)
	return w, nil
}

// beyond allows one attempt to solve a conflict although no try is left, because a person asked for it. It is on
// disk before the attempt, so a restart gives no second one.
func (j *job) beyond() (bool, error) {
	w := j.granted
	if w == nil || w.Extra {
		return false, nil
	}
	if err := j.ask(); err != nil {
		return false, err
	}
	w.Extra, w.tries, w.fresh, j.owed = true, j.tries, true, true
	return true, j.store(j.box)
}

// regain takes the attempt of beyond back when a drain gave back a try for it, because it did not begin.
func (j *job) regain() {
	if w := j.granted; w != nil && w.fresh && j.tries < w.tries {
		j.tries, w.Extra, w.fresh = w.tries, false, false
	}
}
