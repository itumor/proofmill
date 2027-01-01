package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
)

// reservationsOf opens the reservations of the factory for a route, or returns nil when the route wants none. All
// routes of a factory share them, as they share its name.
func reservationsOf(env ports.Env, gate *outgoing.Gate) (*reserve.Store, error) {
	if !env.Route.ReserveTickets {
		return nil, nil
	}
	return reserve.Open(filepath.Dir(env.Data), gate, env.Record)
}

// ReservedIn is the repo that has the reservation of a job. The factory itself writes the ticket of an update and of
// a first test, and each of them belongs to one repo.
func ReservedIn(route config.Route, key, repo string) string {
	if repo != "" && (isBaseline(key) || strings.HasPrefix(key, "bot_")) {
		return repo
	}
	return route.To.Repos[0]
}

// PlaceOf says where a repo is, for its reservations.
func PlaceOf(f ports.Forge, repo string) reserve.Place {
	url, env, _ := f.Remote(repo)
	return reserve.Place{Repo: repo, URL: url, Env: env}
}

// Reservations opens the reservations for what follows after a job, or returns nil when the route wants none.
func Reservations(env ports.Env) (*reserve.Store, error) {
	return reservationsOf(env, outgoing.New(env, nil))
}

// StillOpen asks the forge whether a ticket has an open request in a repo of the route, whoever opened it.
func StillOpen(ctx context.Context, f ports.Forge, route config.Route, key string) (bool, error) {
	for _, repo := range route.To.Repos {
		base, err := f.Base(ctx, repo)
		if err != nil {
			return false, err
		}
		q, err := f.Find(ctx, repo, base, branchOf(key))
		if errors.Is(err, ports.ErrNotFound) {
			continue
		} else if err != nil {
			return false, err
		}
		if s, err := f.State(ctx, repo, q.ID); s.State != "merged" && s.State != "closed" {
			return true, err
		}
	}
	return false, nil
}

// Renewals takes care of every reservation of a route, as often as somebody calls it. What goes wrong with one of
// them does not stop the others.
func Renewals(ctx context.Context, env ports.Env) error {
	if !env.Route.ReserveTickets {
		return nil
	}
	store, err := Reservations(env)
	if err != nil {
		return err
	}
	list, err := store.Mine()
	if err != nil || len(list) == 0 {
		return err
	}
	forge, err := Forge(env)
	if err != nil {
		return err
	}
	var errs []error
	for _, repo := range env.Route.To.Repos {
		p := PlaceOf(forge, repo)
		for _, st := range list {
			if st.Where != reserve.Where(p.URL) || ctx.Err() != nil {
				continue
			}
			one, end := context.WithTimeout(ctx, reserve.Pause/5) // one silent answer must not cost the others their renewal
			if err := store.Tend(one, p, st.Key); err != nil && ctx.Err() == nil {
				_, _, secrets := forge.Remote(repo)
				errs = append(errs, fmt.Errorf("%s: %s", st.Key, patch.Hide(err.Error(), secrets)))
			}
			end()
		}
	}
	return errors.Join(errs...)
}

// reservedAt is where the reservation of the job is.
func (j *job) reservedAt() reserve.Place {
	return PlaceOf(j.forge, ReservedIn(j.route, j.ticket.Key, j.in))
}

// reserve takes the ticket for this factory before anything costs money. ready is finished work of an earlier run.
// With room, the job also needs one of the places of open_requests: a factory that may not start a job must not keep
// a ticket from another one. An empty state means that the job goes on.
func (j *job) reserve(ctx context.Context, ready *box, room bool) (string, error) {
	if j.reserved == nil {
		return "", nil
	}
	if _, err := j.cfg.Writer(j.ticket.Labels); err != nil || !j.mayBegin().Allow {
		return "", nil // mayStart says no in a moment, and then nobody needs the ticket
	}
	if room {
		if state, err := j.room(ctx); state != "" {
			return state, err
		}
	}
	var busy *reserve.Busy
	look, tries := false, j.tries
	if err := j.attempt(ctx, "start", func() (err error) {
		if look, err = j.reserved.Take(ctx, j.reservedAt(), j.ticket.Key); errors.As(err, &busy) {
			return nil // an answer, and no error of this step
		}
		return err
	}); err != nil {
		return "failed", err
	}
	j.tries = tries // those of a server that was away are not taken from the writer
	if busy != nil {
		j.open, j.settled = true, !busy.News
		return "waiting", busy
	}
	j.mine = true
	if !look {
		return "", nil
	}
	return j.leftOver(ctx, ready)
}

// leftOver looks for what the factory before this one left of the ticket. A request or a branch that is not our own
// belongs to a person now: nobody here knows which checks it passed.
func (j *job) leftOver(ctx context.Context, ready *box) (string, error) {
	var found, urls []string // urls of requests that are merged or closed
	open := false
	for _, repo := range j.route.To.Repos {
		if err := j.attempt(ctx, "start", func() error {
			tip, err := j.remote(ctx, repo, j.branch())
			if err != nil {
				return err
			}
			if tip != "" && j.knows(ctx, ready, repo, tip) {
				return nil
			}
			base, err := j.forge.Base(ctx, repo)
			if err != nil {
				return err
			}
			q, err := j.forge.Find(ctx, repo, base, j.branch())
			if errors.Is(err, ports.ErrNotFound) {
				if tip != "" {
					found = append(found, fmt.Sprintf("the branch %s in %s", j.branch(), repo))
				}
				return nil
			} else if err != nil {
				return err
			}
			s, err := j.forge.State(ctx, repo, q.ID)
			if s.State == "" { // else only the CI cannot be read, which does not matter here
				return errors.Join(errors.New("the forge does not say how the request is"), err)
			}
			if open = open || s.State == "open"; s.State != "open" {
				urls = append(urls, q.URL)
			}
			found = append(found, fmt.Sprintf("the request %s , which is %s", q.URL, s.State))
			return nil
		}); err != nil {
			return "failed", err // the ticket stays ours, and the next run looks again
		}
	}
	place := j.reservedAt()
	if len(found) == 0 {
		if err := j.reserved.Looked(ctx, place, j.ticket.Key); err != nil {
			return "failed", err
		}
		return "", nil
	}
	if len(urls) == len(j.route.To.Repos) { // the work is over, as if this factory had done it
		j.res.Requests = urls
		return "exists", nil
	}
	if open { // until a person merged or closed it, no other factory may take the ticket
		if err := j.reserved.Opened(ctx, place, j.ticket.Key); err != nil {
			return "failed", err
		}
	}
	return "refused", fmt.Errorf("another factory worked on this ticket before and left %s. This one opens no second request, so a person has to look", strings.Join(found, " and "))
}

// knows reports whether a commit on the branch of the ticket is from this factory.
func (j *job) knows(ctx context.Context, ready *box, repo, commit string) bool {
	if ready == nil {
		return false
	}
	return slices.Contains(ready.Old[repo], commit) || slices.ContainsFunc(ready.Units, func(u boxUnit) bool {
		if u.Repo != repo {
			return false
		}
		if u.Commit == commit || u.Merge != nil && u.Merge.Head == commit {
			return true
		}
		git := filepath.Join(j.ledger.Outbox(j.ticket.Key), u.Git) // a repair is stored before its push
		_, err := patch.Git(ctx, git, []string{"GIT_DIR=" + git}, nil, "merge-base", "--is-ancestor", commit, u.Commit)
		return err == nil
	})
}

// stillMine asks the server, directly before something is sent, whether the ticket is still ours. Any error means
// that the step is not done.
func (j *job) stillMine(ctx context.Context) error {
	if j.reserved == nil {
		return nil
	}
	return j.reserved.Renew(ctx, j.reservedAt(), j.ticket.Key)
}

// send is every push of a change.
func (j *job) send(ctx context.Context, p outgoing.Push) error {
	p.Ask = j.stillMine
	return j.scan.Push(ctx, p)
}

// takenOver says that the regular renewal found the ticket with another factory. It asks nobody, so a model can wait for it.
func (j *job) takenOver() error {
	if !j.mine {
		return nil
	}
	st, err := j.reserved.State(j.reservedAt(), j.ticket.Key)
	if err != nil {
		return err
	}
	return st.Gone()
}

// hasRequest says that a request of the job is open, so the reservation stays until it is merged or closed.
func (j *job) hasRequest(ctx context.Context) error {
	if j.reserved == nil {
		return nil
	}
	return j.reserved.Opened(ctx, j.reservedAt(), j.ticket.Key)
}

// giveBack frees the ticket when the job has ended for good and no request of it is open. What goes wrong here
// changes nothing for the job: the regular renewal tries it again.
func (j *job) giveBack(ctx context.Context, state string) {
	if !j.mine {
		return
	}
	ctx, end := context.WithTimeout(ctx, reserve.Pause/5)
	defer end()
	place, key := j.reservedAt(), j.ticket.Key
	st, err := j.reserved.State(place, key)
	if err != nil || st.Open || !st.Mine() {
		return
	}
	if len(j.res.Requests) > 0 { // one that was there already
		if err := j.hasRequest(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "the reservation of %s: %v\n", key, err)
		}
		return
	}
	if state != solved {
		if end, _, err := j.ledger.Settled(key, j.print); err != nil || end == "" {
			return // a later run goes on with it
		}
	}
	if err := j.reserved.Free(ctx, place, key); err != nil {
		fmt.Fprintf(os.Stderr, "the reservation of %s is not given back yet: %s\n", key, patch.Hide(err.Error(), j.known()))
	}
}
