package gates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

// Quiet is how long no new check may have appeared before a merge at once. A CI can start a job late.
var Quiet = time.Minute

// remember writes down where the text of the ticket comes from, before the work on it begins. A proof stays
// when a later look finds the same text, label and people but no proof: on Gitea the comments of the factory
// itself hide it. Whoever sets a label again starts new work, so that look always counts.
func (g *gates) remember(t contract.Ticket) error {
	now := t.Origin
	if now == nil {
		now = &contract.Origin{Text: contract.TextHash(t.Title, t.Body), Why: "these tickets do not say who may write to the repo"}
	}
	recs, err := audit.Read(g.log)
	if err != nil {
		return err
	}
	if was := originOf(recs, t.Key); was != nil && was.Server == now.Server && was.Text == now.Text && was.Labeled.Equal(now.Labeled) &&
		slices.Equal(was.People, now.People) && (was.Why == now.Why || was.Why == "") {
		return nil
	}
	return g.env.Record("ticket.origin", t.Key, now)
}

func originOf(recs []audit.Record, job string) (last *contract.Origin) {
	for _, r := range recs {
		var o contract.Origin
		if r.Job == job && r.Action == "ticket.origin" && json.Unmarshal(r.Detail, &o) == nil {
			last = &o
		}
	}
	return last
}

// bare returns the forge below its wrappers. One of them remembers answers, and here only a new one counts.
func bare(f ports.Forge) ports.Forge {
	for {
		w, ok := f.(interface{ Unwrap() ports.Forge })
		if !ok {
			return f
		}
		f = w.Unwrap()
	}
}

// question asks the tracker and the forge everything that the log cannot know, directly before a merge.
type question struct {
	env   ports.Env
	forge ports.Forge
}

// state asks the forge about a request that merges into base.
func (q question) state(ctx context.Context, u *autonomy.Unit, base string) (st ports.RequestState, against string, err error) {
	if st, err = q.forge.State(ctx, u.Repo, u.ID); err != nil {
		return st, "", err
	}
	if against = autonomy.Speaks(u, st); against == "" && st.Base != base {
		against = fmt.Sprintf("it merges into %s and not into %s", st.Base, base)
	}
	if against == "" && slices.ContainsFunc(st.Checks, func(c string) bool { return !slices.Contains(u.Checks, c) }) {
		against = "a new check appeared a moment ago"
	}
	return st, against, nil
}

// first asks everything that needs no approval of the second account.
func (q question) first(ctx context.Context, u *autonomy.Unit) (f ports.Guarded, st ports.RequestState, base, against string, err error) {
	f, ok := q.forge.(ports.Guarded)
	if !ok {
		return nil, st, "", "this forge cannot say who may write and who asked for changes", nil
	}
	if against, err = q.origin(ctx, f, u); against != "" || err != nil {
		return f, st, "", against, err
	}
	if base, err = q.forge.Base(ctx, u.Repo); err != nil {
		return f, st, "", "", err
	}
	st, against, err = q.state(ctx, u, base)
	return f, st, base, against, err
}

// look says what would stop the merge anyway, before a second review costs money. It approves nothing.
func (q question) look(ctx context.Context, u *autonomy.Unit) (against string, err error) {
	_, st, _, against, err := q.first(ctx, u)
	if err != nil || against != "" {
		return against, err
	}
	if q.env.Config.Connections[q.env.Route.To.Connection].Approver == "" {
		return st.Barred, nil // with a second account, its approval can be what the rules wait for
	}
	return "", nil
}

// ask returns the reasons for the merge, or what speaks against it.
func (q question) ask(ctx context.Context, u *autonomy.Unit) (reasons []string, against string, err error) {
	f, st, base, against, err := q.first(ctx, u)
	if err != nil || against != "" {
		return nil, against, err
	}
	by, err := f.Approve(ctx, u.Repo, u.ID, u.Head)
	if err != nil {
		return nil, "", fmt.Errorf("the second account cannot approve: %w", err)
	}
	review := "no second account is configured, so nobody approved it on the forge"
	if by != "" {
		review = "the second account " + by + " approved this commit"
		if st, against, err = q.state(ctx, u, base); err != nil || against != "" { // the review took time, and its rules can be new
			return nil, against, err
		}
	}
	if st.Barred != "" {
		return nil, st.Barred, nil
	}
	return []string{
		"the CI of the forge passed for this commit: " + strings.Join(st.Checks, ", "),
		"there is no conflict, and nobody asked for changes",
		fmt.Sprintf("the text of the ticket is the one that stood there when the label was set at %s, and everybody who wrote it or set the label may write to %s: %s",
			u.Origin.Labeled.UTC().Format(time.RFC3339), u.Repo, strings.Join(u.Origin.People, ", ")),
		review,
	}, "", nil
}

// origin checks the people behind the ticket with the rights of today, and that its text is still the same.
func (q question) origin(ctx context.Context, f ports.Guarded, u *autonomy.Unit) (against string, err error) {
	o := u.Origin
	switch {
	case o == nil:
		return "the log does not say where the text of the ticket comes from", nil
	case o.Why != "":
		return "nobody can vouch for the text of the ticket: " + o.Why, nil
	case len(o.People) == 0 || o.Labeled.IsZero():
		return "the log does not say who wrote the ticket and when the label was set", nil
	case !strings.EqualFold(o.Server, f.Server()):
		return "the ticket is on another server than the repo, so its author cannot be found there", nil
	}
	for _, who := range o.People {
		if may, err := f.MayWrite(ctx, u.Repo, who); err != nil {
			return "", err
		} else if !may {
			return fmt.Sprintf("%s wrote a part of the ticket or set its label, and may not write to %s", who, u.Repo), nil
		}
	}
	in, ok, err := ports.One[ports.Intake](q.env, "intake")
	if err != nil {
		return "", err
	}
	r, can := in.(ports.TextReader)
	if !ok || !can {
		return "the tracker cannot say what the ticket says now", nil
	}
	now, err := r.TextNow(ctx, contract.Ticket{Key: u.Job})
	if err == nil && now != o.Text {
		return "the text of the ticket was changed after the job had read it", nil
	}
	return "", err
}

// again lets the factory merge at once in a repo again, after a merge had turned it off. Other repos of the
// same project stay off, because nobody named them.
func again(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New("merge-again needs one repo, for example: merge-again acme/app")
	}
	if err := may(e, "configure"); err != nil {
		return err
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	name, repo, exact := strings.Cut(args[0], ":")
	if !exact {
		repo = name
	}
	state := autonomy.Replay(recs, false)
	var found *config.Route
	for _, r := range e.Config.Routes {
		if exact && r.To.Connection != name || !slices.ContainsFunc(r.To.Repos, func(x string) bool { return strings.EqualFold(x, repo) }) {
			continue
		}
		r.To.Repos = []string{repo}
		if state.Locked(e.Config, r) == nil {
			continue
		}
		if found != nil && autonomy.Server(e.Config, *found) != autonomy.Server(e.Config, r) {
			return fmt.Errorf("%s is off on two servers, so name the connection too: merge-again %s:%s", repo, r.To.Connection, repo)
		}
		found = &r
	}
	if found == nil {
		return fmt.Errorf("no merge has turned anything off for %s", args[0])
	}
	if err := autonomy.TurnOn(func(action, job string, detail any) error {
		_, err := log.Append(e.Actor, action, job, detail)
		return err
	}, e.Config, *found, autonomy.ByAdmin); err != nil {
		return err
	}
	if recs, err = log.Records(); err != nil {
		return err
	}
	state = autonomy.Replay(recs, false)
	for _, r := range e.Config.Routes {
		for _, x := range r.To.Repos {
			one := r
			if one.To.Repos = []string{x}; r.To.Connection == found.To.Connection && slices.ContainsFunc(r.To.Repos, func(x string) bool { return strings.EqualFold(x, repo) }) && state.Locked(e.Config, one) != nil {
				fmt.Printf("%s is on again. Its project still waits for a person, because %s is off too.\n", repo, x)
			}
		}
	}
	return nil
}
