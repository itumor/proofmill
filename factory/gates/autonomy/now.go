package autonomy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/ports"
)

// now handles a request at level auto_now, which merges without trust. Everything that speaks against it
// goes into the log, so that the page of the job says why a person has to merge.
func (s Sweeper) now(ctx context.Context, u *Unit, st ports.RequestState) (string, error) {
	hold := func(why string) (string, error) {
		if why == u.Held {
			return "", nil
		}
		return "held back: " + why, s.Record("autonomy.held", u.Job, event{Route: u.Route, Repo: u.Repo, ID: u.ID, Head: st.Head, Why: why})
	}
	if st.Head == u.Head {
		if fresh := missing(st.Checks, u.Checks); len(fresh) > 0 {
			u.Checks, u.Since = append(u.Checks, fresh...), time.Now()
			if err := s.Record("autonomy.checks", u.Job, event{Route: u.Route, Repo: u.Repo, ID: u.ID, Head: st.Head, Checks: fresh}); err != nil {
				return "", err
			}
		}
	}
	if st.CI == "" { // somebody stopped the factory or changed a switch a moment ago
		return "", nil
	}
	recs, err := s.Read() // a failure of another merge may be newer than the start of this sweep
	if err != nil {
		return "", err
	}
	state := Replay(recs, s.Test)
	i := slices.IndexFunc(state.Units, func(o *Unit) bool { return o.Seq == u.Seq })
	if i < 0 || state.Units[i].Done {
		return "", nil
	}
	if why := s.against(state, u, st); why != "" {
		return hold(why)
	}
	if s.May != nil {
		if d := s.May(u.Job, u.Class); !d.Allow {
			return hold("the policy does not allow it: " + d.Reason)
		}
	}
	if s.Now == nil {
		return hold("nobody can check this request")
	}
	reasons, why, err := s.Now(ctx, u)
	if err != nil {
		why = "a question before the merge has no answer: " + err.Error()
	}
	if why != "" {
		line, bad := hold(why)
		if bad != nil {
			err = bad
		}
		return line, err
	}
	return s.merge(ctx, u, append([]string{
		fmt.Sprintf("the project merges as soon as everything passes, and class %s is not protected", u.Class),
		"every check of the factory passed for commit " + u.Head,
		"a second model reviewed it: " + u.Review,
	}, reasons...))
}

// against returns the first thing in the log or on the forge that speaks against a merge, or "".
func (s Sweeper) against(state State, u *Unit, st ports.RequestState) string {
	if off := state.Locked(u.Route); off != nil {
		return "merging without a person is off for this project until an admin turns it on again: " + off.Why
	}
	if why := Speaks(u, st); why != "" {
		return why
	}
	if u.Failed() {
		return fmt.Sprintf("the forge refused the merge %d times", tries)
	}
	if wait := s.Quiet - time.Since(u.Since); wait > 0 {
		return "a check may still appear, so the factory waits a moment after the last new one"
	}
	for _, o := range state.Units { // one merge at a time, or a second one could follow a broken first one
		switch {
		case !o.Ours || o.Seq == u.Seq || o.Level != "auto_now" || !strings.EqualFold(o.Repo, u.Repo):
		case !o.Done && !o.Failed():
			return "nobody knows yet whether the merge of " + o.Job + " worked"
		case o.Merged && o.Main == "":
			return "the CI of the main branch has not finished after the merge of " + o.Job
		}
	}
	return ""
}

// Speaks returns what in the state of a request speaks against a merge at once, or "". In doubt it does.
func Speaks(u *Unit, st ports.RequestState) string {
	switch {
	case st.State != "open":
		return "the request is " + st.State
	case st.Head != u.Head:
		return "somebody pushed to the branch after the review, so the commit is not the one that was judged"
	case u.Siblings != 1:
		return fmt.Sprintf("the job has %d requests, and only a person can merge them together", u.Siblings)
	case !u.Green:
		return "not every check of the factory passed: " + u.Why
	case u.Review == "":
		return "no second model reviewed the change"
	case st.Conflict:
		return "it conflicts with the main branch"
	case len(st.Against) > 0:
		return strings.Join(st.Against, ", ") + " asked for changes"
	case st.CI == "none":
		return "no CI has said anything about this commit"
	case st.CI == "pending":
		return "the CI is not finished"
	case st.CI != "passed":
		return "the CI of the forge failed"
	case len(st.Checks) == 0:
		return "the forge does not name the checks that passed"
	}
	if gone := missing(u.Checks, st.Checks); len(gone) > 0 {
		return "a check is gone that was there before: " + strings.Join(gone, ", ")
	}
	return ""
}

// missing returns what is in want and not in have.
func missing(want, have []string) (out []string) {
	for _, w := range want {
		if !slices.Contains(have, w) && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// Following is how long a main branch may stay without any CI after a merge before nobody expects one.
const Following = 10 * time.Minute

// Watched is how long a main branch is asked again after its CI passed. A slow job can start and fail later.
const Watched = 2 * time.Hour

// Follow asks for the CI of the main branch after each merge that the factory did at once. When it failed,
// the project does not merge at once any more.
func (s Sweeper) Follow(ctx context.Context, main func(ctx context.Context, repo, id string) (state, link string, err error)) ([]string, error) {
	recs, err := s.Read()
	if err != nil {
		return nil, err
	}
	var did []string
	var errs []error
	for _, u := range Replay(recs, s.Test).Units {
		if !u.Ours || !u.Merged || u.Level != "auto_now" || u.Main == "failed" || u.Main != "" && time.Since(u.At) > Watched || !shares(u.Route, RouteID(s.Config, s.Route)) {
			continue
		}
		state, link, err := main(ctx, u.Repo, u.ID)
		switch {
		case err != nil: // the others still get their question
			errs = append(errs, fmt.Errorf("the CI after the merge of %s: %w", u.Job, err))
			continue
		case state == "failed":
			why := "the CI of the main branch failed after the merge of " + u.Job + ", see " + link
			if err := TurnOff(recs, s.Record, u.Job, u.Route, why); err != nil { // before the record that ends the questions
				return did, errors.Join(append(errs, err)...)
			}
			did = append(did, u.Job+" in "+u.Repo+": "+why)
		case state == "passed" && u.Main != "passed" && time.Since(u.At) > s.Quiet:
		case state == "none" && u.Main == "" && time.Since(u.At) > Following:
		default:
			continue
		}
		if err := s.Record("autonomy.main", u.Job, event{Route: u.Route, Repo: u.Repo, ID: u.ID, CI: state}); err != nil {
			return did, errors.Join(append(errs, err)...)
		}
	}
	return did, errors.Join(errs...)
}

// TurnOff ends merging at once for the project of a route. It does so once for each job, because a look
// that is repeated must not undo what an admin decided after the first one.
func TurnOff(recs []audit.Record, record Record, job, route, why string) error {
	if slices.ContainsFunc(recs, func(r audit.Record) bool { return r.Job == job && r.Action == "autonomy.off" }) {
		return nil
	}
	return record("autonomy.off", job, Off{Route: route, Why: why})
}

// TurnOn lets the project of a route merge at once again. Only an admin may ask for it.
func TurnOn(record Record, route string) error {
	return record("autonomy.on", "", Off{Route: route, Why: "an admin turned it on again"})
}
