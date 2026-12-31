package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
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
	i := state.find(u)
	if i < 0 || state.Units[i].Done {
		return "", nil
	}
	u = state.Units[i] // the evidence may be newer too
	classes := []string{u.Class}
	if u.Second != nil {
		classes = u.Second.Classes
		if why := state.person(s.Config, s.Route, u); why != "" {
			return hold(why)
		}
	}
	if why := s.against(state, u, st); why != "" {
		return hold(why)
	}
	for _, class := range classes {
		if s.May == nil {
			break
		}
		if d := s.May(u.Job, class); !d.Allow {
			return hold("the policy does not allow it: " + d.Reason)
		}
	}
	if s.Now == nil {
		return hold("nobody can check this request")
	}
	first := fmt.Sprintf("the project merges as soon as everything passes, and class %s is not protected", u.Class)
	if u.Second != nil {
		if line, yes, err := s.second(ctx, u, hold); !yes {
			return line, err
		}
		first = fmt.Sprintf("the project merges as soon as everything passes, and lets a second review decide about %s: %s said yes to each of %d places",
			strings.Join(classes, ", "), u.Reviewed.Model, len(u.Second.Places))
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
		first,
		"every check of the factory passed for commit " + u.Head,
		"a second model reviewed it: " + u.Review,
	}, reasons...))
}

// against returns the first thing in the log or on the forge that speaks against a merge, or "".
func (s Sweeper) against(state State, u *Unit, st ports.RequestState) string {
	if off := state.Holds(s.Config, s.Route, u); off != nil {
		return "merging without a person is off for this project " + state.Until(s.Config, s.Route) + ": " + off.Why
	}
	if why := Speaks(u, st); why != "" {
		return why
	}
	if why := u.failed(); why != "" {
		return why
	}
	if wait := s.Quiet - time.Since(u.Since); wait > 0 {
		return "a check may still appear, so the factory waits a moment after the last new one"
	}
	for _, o := range state.Units { // one merge at a time, or a second one could follow a broken first one
		switch {
		case !o.Ours || o.Seq == u.Seq || !o.on(Server(s.Config, s.Route), s.Route.To.Connection, u.Repo):
		case !o.Done && o.begun && !o.Failed():
			return "nobody knows yet whether the merge of " + o.Job + " worked"
		case state.watched(o) && o.Main == "":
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
	case objection(st) != "":
		return objection(st)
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

// objection returns why nobody may merge this request without a person at any level, or "".
func objection(st ports.RequestState) string {
	switch {
	case st.Conflict:
		return "it conflicts with the main branch"
	case len(st.Against) > 0:
		return strings.Join(st.Against, ", ") + " asked for changes"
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

// Here reports whether the request is in a repo of the route.
func (s Sweeper) Here(u *Unit) bool {
	return slices.ContainsFunc(s.Route.To.Repos, func(repo string) bool { return u.on(Server(s.Config, s.Route), s.Route.To.Connection, repo) })
}

// Follow asks for the CI of the main branch after each merge of the factory in the repos of a route that
// merges at once, also after those at level auto. When it failed, the project does not merge at once any more.
func (s Sweeper) Follow(ctx context.Context, main func(ctx context.Context, repo, id string) (state, link string, err error)) ([]string, error) {
	recs, err := s.Read()
	if err != nil {
		return nil, err
	}
	var did []string
	var errs []error
	all := Replay(recs, s.Test)
	for _, u := range all.Units {
		if !all.watched(u) || u.Main == "failed" || u.Main != "" && time.Since(u.At) > Watched || !s.Here(u) {
			continue
		}
		state, link, err := main(ctx, u.Repo, u.ID)
		switch {
		case err != nil: // the others still get their question
			errs = append(errs, fmt.Errorf("the CI after the merge of %s: %w", u.Job, err))
			continue
		case state == "failed":
			why := "the CI of the main branch failed after the merge of " + u.Job + ", see " + link
			if err := TurnOff(s.Config, recs, s.Record, u.Job, "main "+u.Repo+" "+u.ID, s.Route, why); err != nil { // before the record that ends the questions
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

// TurnOff ends merging at once in the repos of a route. It does so once for each cause in a job: a look that
// is repeated must not undo what an admin decided after the first one, and another failure is news.
func TurnOff(c *config.Config, recs []audit.Record, record Record, job, cause string, r config.Route, why string) error {
	if slices.ContainsFunc(recs, func(r audit.Record) bool {
		var o Off
		return r.Job == job && r.Action == "autonomy.off" && json.Unmarshal(r.Detail, &o) == nil && o.Cause == cause
	}) {
		return nil
	}
	o := off(c, r)
	o.Why, o.Cause = why, cause
	return record("autonomy.off", job, o)
}

// ByAdmin is why a route merges at once again when an admin asked for it.
const ByAdmin = "an admin turned it on again"

// TurnOn lets the repos of a route merge at once again, and no others. Only an admin may ask for it, or
// the factory itself where Broken allows that.
func TurnOn(record Record, c *config.Config, r config.Route, why string) error {
	o := off(c, r)
	o.Why = why
	return record("autonomy.on", "", o)
}
