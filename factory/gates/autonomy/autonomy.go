// Package autonomy decides whether a request may merge without a person. It keeps no state of its
// own: everything follows from the audit log, so whoever trusts the log can check each decision.
package autonomy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// Needed is the number of right shadow decisions in a row that unlocks auto.
const Needed = 20

// Key is what earns or loses trust: one change class of one route.
type Key struct {
	Route string `json:"route"`
	Class string `json:"class"`
}

// RouteID names a route by what it connects and by who writes. A route that reads or writes
// elsewhere starts again, and so does one with another engine, pack or model. With a table of labels
// or profiles, the table and every model that it selects count too, so that none uses the trust of
// another one.
func RouteID(c *config.Config, r config.Route) string {
	w := c.Models["writer"]
	parts := []any{r.From, r.To.Connection, r.To.Repos, r.Engine, r.Pack, w.Harness, w.Provider, w.Model}
	if table := c.Labels(); len(table) > 0 { // without one, the name and its trust stay as they were
		models := map[string][]string{}
		for _, profile := range table {
			m := c.Models[profile]
			models[profile] = []string{m.Harness, m.Provider, m.Model}
		}
		parts = append(parts, table, models)
	}
	if names := c.Profiles(); len(names) > 0 { // a plan may choose one of them, so they count in the same way
		profiles := map[string][]string{}
		for _, name := range names {
			role, _ := c.ProfileRole(name)
			m := c.Models[role]
			profiles[name] = []string{role, m.Harness, m.Provider, m.Model}
		}
		parts = append(parts, "profiles", profiles)
	}
	if chains := further(c); len(chains) > 0 { // each of them may write, so another chain starts again
		parts = append(parts, "failover", chains)
	}
	b, _ := json.Marshal(parts)
	return string(b)
}

// further returns the models that failover may put in the place of a writer, by role.
func further(c *config.Config) map[string][]string {
	if !c.Failover() {
		return nil
	}
	roles := append([]string{"writer"}, slices.Collect(maps.Values(c.Labels()))...)
	for _, name := range c.Profiles() {
		role, _ := c.ProfileRole(name)
		roles = append(roles, role)
	}
	out := map[string][]string{}
	for _, role := range roles {
		if more := c.Further[role]; len(more) > 0 {
			out[role] = more
		}
	}
	return out
}

// The details of the records that this package reads and writes.
type (
	Opened struct {
		Key
		Level string `json:"level"`
		Repo  string `json:"repo"`
		ID    string `json:"id"`
		Head  string `json:"head"`
		Green bool   `json:"green"` // all evidence of the factory passed
		Why   string `json:"why,omitempty"`
		Test  bool   `json:"test,omitempty"` // replayed test data, which never counts for a real merge

		// Only at level auto_now:
		Review string           `json:"review,omitempty"` // what the second model said, when it had nothing against it
		Origin *contract.Origin `json:"origin,omitempty"` // where the text of the ticket comes from

		Server string `json:"server,omitempty"` // of the repo; older records do not have it
		Place  string `json:"place,omitempty"`  // the file and the line that gave the class, see Where; older records do not have it

		// Only when a second review may decide. The level is propose then, so that an older version leaves it to a person.
		Second *Second `json:"second,omitempty"`
	}
	event struct {
		Route  string `json:"route"`
		Repo   string `json:"repo"`
		ID     string `json:"id"`
		Would  bool   `json:"would_merge,omitempty"`
		Merged bool   `json:"merged,omitempty"`
		Head   string `json:"head,omitempty"`
		Why    string `json:"why,omitempty"`

		// Of a merge that did not work: it was no refusal by the forge. Older records do not have it.
		Unanswered bool `json:"unanswered,omitempty"`
		NotAsked   bool `json:"not_asked,omitempty"` // the factory itself held it back before the call
		GaveUp     bool `json:"gave_up,omitempty"`   // with "held": the forge shows it open, a day after a try without an answer

		Reasons []string `json:"reasons,omitempty"` // why the factory may merge at once
		Checks  []string `json:"checks,omitempty"`  // of the forge, for this head
		CI      string   `json:"ci,omitempty"`      // of the main branch after the merge

		Second *Review `json:"second,omitempty"` // with "second", and with "merging" after a yes
	}
	revert struct {
		Practised bool `json:"practised"`
		Test      bool `json:"test,omitempty"`
	}
)

// Unit is one request of a route at level shadow, auto or auto_now. Its own level is propose when its class is protected.
type Unit struct {
	Opened
	Job      string
	Seq      int
	Ready    bool      // the job ended, so all its requests are known
	Would    *bool     // the shadow decision
	decided  int       // its record number
	Ours     bool      // the factory merged it, or tried to
	last     string    // the commit of its last try
	refusals int       // how often the forge refused the merge
	silent   time.Time // when a try to merge got no answer for the first time
	gaveUp   bool      // the factory does not try again after silence
	begun    bool      // a call to merge may be under way, or its end is not known
	Done     bool      // merged or closed
	Merged   bool
	Siblings int // requests of the same job, this one included

	Held   string    // the last reason why it did not merge at once
	Checks []string  // every check that the forge ever showed for the head
	Since  time.Time // when the last of them appeared
	Main   string    // the CI of the main branch after the merge: passed, failed or none; empty while nobody knows
	At     time.Time // of the merge

	Asked    bool    // a second review began for this commit
	Reviewed *Review // what it said
}

// A forge can refuse for a moment, for example while it computes whether a request has conflicts.
const tries = 3

// patience is how long the factory asks again when the forge says nothing about a request.
const patience = 24 * time.Hour

// Failed says that the factory gave up and a person takes over.
func (u *Unit) Failed() bool { return u.failed() != "" }

func (u *Unit) failed() string {
	switch {
	case u.refusals >= tries:
		return fmt.Sprintf("the forge refused the merge %d times", tries)
	case u.gaveUp:
		return "the merge did not work for a day, because the forge gave no clear answer"
	}
	return ""
}

type Trust struct {
	Streak    int
	Practised bool
	since     int // decisions before this record do not count any more
}

func (t Trust) Unlocked() bool { return t.Streak >= Needed && t.Practised }

type State struct {
	Units []*Unit
	Trust map[Key]Trust
	Off   []Off // projects that do not merge at once any more, because a merge went wrong
	Back  []Back

	dark    map[string]int    // by project: the record with which an admin turned the dark on
	repairs map[string]string // jobs whose ticket the factory wrote to repair a target branch, with its repo
	taken   map[string]bool   // jobs whose change a person took back
}

// Off is the end of merging at once in the repos of a project, until an admin turns them on again.
type Off struct {
	Connection string   `json:"connection"`
	Server     string   `json:"server,omitempty"`
	Repos      []string `json:"repos"`
	Job        string   `json:"-"`
	Why        string   `json:"why"`
	Cause      string   `json:"cause,omitempty"` // what went wrong with the job, in words that stay the same in every look
}

// Locked returns why this route does not merge at once, or nil. One repo that is off is enough. Another
// model, label or spelling turns nothing on again, and neither does a connection with a new name or address.
func (s State) Locked(c *config.Config, r config.Route) *Off {
	want := off(c, r)
	for i, o := range s.Off {
		if o.near(want) && slices.ContainsFunc(o.Repos, want.has) {
			return &s.Off[i]
		}
	}
	return nil
}

// Broken returns the repos whose target branch has to pass its checks before this route merges at once again
// by itself. It returns nothing when an admin has to turn it on: outside auto mode and the dark, when anything but a broken
// target branch turned it off, and when a project that is not in auto mode merges at once in one of the repos.
func (s State) Broken(c *config.Config, r config.Route) (repos []string) {
	if !r.Alone() || slices.ContainsFunc(c.Routes, func(o config.Route) bool { return !o.Alone() && o.MayMerge() == 2 && Shared(c, o, r) }) {
		return nil
	}
	want := off(c, r)
	for _, o := range s.Off {
		if !o.near(want) || !slices.ContainsFunc(o.Repos, want.has) {
			continue
		}
		cause := strings.Fields(o.Cause)
		if len(cause) != 3 || cause[0] != "main" || !want.has(cause[1]) {
			return nil
		}
		if !slices.Contains(repos, cause[1]) {
			repos = append(repos, cause[1])
		}
	}
	return repos
}

// Holds returns the lock that keeps the factory from merging u at once, or nil. It is the one of the project,
// but not for the job that repairs the broken branch, because the branch would stay broken without it. After
// a repair that broke the branch as well, a person has to look.
func (s State) Holds(c *config.Config, r config.Route, u *Unit) *Off {
	lock := s.Locked(c, r)
	repo := s.repairs[u.Job]
	if lock == nil || repo == "" || !strings.EqualFold(repo, u.Repo) ||
		!slices.ContainsFunc(s.Broken(c, r), func(x string) bool { return strings.EqualFold(x, repo) }) ||
		slices.ContainsFunc(s.Off, func(o Off) bool { return s.repairs[o.Job] != "" && o.has(repo) }) {
		return lock
	}
	return nil
}

// Until says what ends a lock.
func (s State) Until(c *config.Config, r config.Route) string {
	if len(s.Broken(c, r)) > 0 {
		return "until the checks of the main branch pass again"
	}
	return "until an admin turns it on again"
}

func off(c *config.Config, r config.Route) Off {
	return Off{Connection: r.To.Connection, Server: Server(c, r), Repos: r.To.Repos}
}

// Shared reports whether two routes write to one repo.
func Shared(c *config.Config, a, b config.Route) bool {
	return State{Off: []Off{off(c, a)}}.Locked(c, b) != nil
}

func (o Off) near(p Off) bool {
	return o.Connection == p.Connection || o.Server != "" && o.Server == p.Server
}

func (o Off) has(repo string) bool {
	return slices.ContainsFunc(o.Repos, func(x string) bool { return strings.EqualFold(x, repo) })
}

// Server is the forge that a route writes to. One repo name on two servers is two repos.
func Server(c *config.Config, r config.Route) string { return c.Connections[r.To.Connection].Server() }

// connection takes the name of the connection out of what RouteID made.
func connection(route string) (name string) {
	var parts []json.RawMessage
	if json.Unmarshal([]byte(route), &parts) == nil && len(parts) > 1 {
		json.Unmarshal(parts[1], &name)
	}
	return name
}

// on reports whether the request is in this repo.
func (u *Unit) on(server, conn, repo string) bool {
	same := connection(u.Route) == conn
	if u.Server != "" && server != "" {
		same = u.Server == server
	}
	return same && strings.EqualFold(u.Repo, repo)
}

// watched reports whether the CI of the main branch matters after this merge. At level auto nobody asked
// for it at the time, so of the old ones only the last merge in a repo says how the main branch is.
func (s State) watched(u *Unit) bool {
	return u.Ours && u.Merged && (u.Level == "auto_now" || u.Second != nil || time.Since(u.At) < Watched || !slices.ContainsFunc(s.Units, func(o *Unit) bool {
		return o.Ours && o.Merged && o.At.After(u.At) && o.on(u.Server, connection(u.Route), u.Repo)
	}))
}

// Replay computes the state. Records marked as test data count only when test is true.
func Replay(recs []audit.Record, test bool) State {
	s := State{Trust: map[Key]Trust{}, repairs: map[string]string{}, taken: map[string]bool{}, dark: map[string]int{}}
	tickets := map[string]string{} // by address: the repo that it repairs
	for _, r := range recs {
		switch r.Action {
		case darkOn:
			var d Darkness
			if json.Unmarshal(r.Detail, &d) == nil {
				s.dark[d.Project] = r.Seq
			}
			continue
		case "main.ticket":
			var d struct{ Repo, URL string }
			if json.Unmarshal(r.Detail, &d) == nil && d.URL != "" {
				tickets[d.URL] = d.Repo
			}
			continue
		case "plan":
			var d struct{ Ticket struct{ URL string } }
			if json.Unmarshal(r.Detail, &d) == nil && tickets[d.Ticket.URL] != "" {
				s.repairs[r.Job] = tickets[d.Ticket.URL]
			}
			continue
		case "sample.judged":
			s.judged(r)
			if a := (Judged{}); json.Unmarshal(r.Detail, &a) == nil && a.Answer == Wrong && !s.taken[r.Job] {
				s.back(r.Job, "a person found a mistake in the change of "+r.Job, true)
			}
			continue
		}
		if state, ok := strings.CutPrefix(r.Action, "job."); ok && state == "opened" {
			for _, u := range s.Units {
				if u.Job == r.Job {
					u.Ready = true
				}
			}
			continue
		}
		kind, ok := strings.CutPrefix(r.Action, "autonomy.")
		if !ok {
			continue
		}
		if kind == "opened" {
			u := &Unit{Job: r.Job, Seq: r.Seq, Siblings: 1}
			if json.Unmarshal(r.Detail, &u.Opened) != nil || (u.Test && !test) {
				continue
			}
			// A run that was killed right after this record writes it again when it starts anew. When
			// anything in it differs, such as the commit, the writer or a check, it is still one request,
			// and what was decided before is void.
			if i := slices.IndexFunc(s.Units, func(o *Unit) bool {
				return o.Job == u.Job && o.ID == u.ID && o.on(u.Server, connection(u.Route), u.Repo)
			}); i >= 0 {
				if o := s.Units[i]; !o.Done && !reflect.DeepEqual(o.Opened, u.Opened) {
					u.Seq, u.Ready, u.Siblings, u.last = o.Seq, o.Ready, o.Siblings, o.last
					u.again(o)
					s.Units[i] = u
				}
				continue
			}
			for _, o := range s.Units {
				if o.Job == u.Job {
					o.Siblings++
					u.Siblings = o.Siblings
				}
			}
			s.Units = append(s.Units, u)
			continue
		}
		if kind == "revert" {
			var d revert
			if json.Unmarshal(r.Detail, &d) == nil && (test || !d.Test) {
				if d.Practised {
					s.revert(r, true)
				} else {
					s.taken[r.Job] = true
					s.distrust(r, "the change of "+r.Job+" was taken back")
					s.back(r.Job, "the change of "+r.Job+" was taken back", true)
				}
			}
			continue
		}
		if kind == "off" || kind == "on" {
			var o Off
			if json.Unmarshal(r.Detail, &o) != nil {
				continue
			}
			if o.Job = r.Job; kind == "off" {
				s.Off = append(s.Off, o)
				if o.Job != "" {
					s.back(o.Job, o.Why, false)
				}
				continue
			}
			for i, x := range s.Off {
				if x.near(o) {
					s.Off[i].Repos = slices.DeleteFunc(x.Repos, o.has)
				}
			}
			s.Off = slices.DeleteFunc(s.Off, func(x Off) bool { return len(x.Repos) == 0 })
			continue
		}
		if kind == "second_on" {
			var b Back
			if json.Unmarshal(r.Detail, &b) == nil {
				s.chosen(b)
			}
			continue
		}
		var e event
		if json.Unmarshal(r.Detail, &e) != nil {
			continue
		}
		i := slices.IndexFunc(s.Units, func(u *Unit) bool {
			same := u.Route == e.Route || (kind == "outcome" || kind == "main") && connection(u.Route) == connection(e.Route)
			return same && u.Job == r.Job && u.Repo == e.Repo && u.ID == e.ID
		})
		if i < 0 {
			continue
		}
		u := s.Units[i]
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		// A look can write down what it found about a commit after the factory has replaced that commit.
		judged := e.Head == u.Head
		switch kind {
		case "held":
			u.Held, u.gaveUp = e.Why, u.gaveUp || judged && e.GaveUp
		case "checks":
			if judged {
				u.Checks, u.Since = append(u.Checks, e.Checks...), at
			}
		case "second_asked":
			u.Asked = u.Asked || judged
		case "second":
			// Two looks can ask at the same time. Then a no stays.
			if judged && u.Second != nil && e.Second != nil && (u.Reviewed == nil || u.Reviewed.Yes) {
				u.Reviewed = e.Second
			}
		case "main":
			u.Main = e.CI
		case "decision":
			if judged && u.Would == nil && !u.Done {
				u.Would, u.decided = &e.Would, r.Seq
			}
		case "merging":
			u.Ours, u.last, u.begun = u.Ours || judged, e.Head, true
		case "merge_failed":
			if e.NotAsked { // nothing began, but the end of an earlier try can still be open
				u.begun = !u.silent.IsZero()
			}
			switch {
			case !judged || e.NotAsked:
			case !e.Unanswered:
				u.refusals++
			case u.silent.IsZero():
				u.silent = at
			}
		case "outcome":
			if !u.Done {
				u.Done, u.Merged, u.At = true, e.Merged, at
				u.Ours = u.Ours || e.Merged && e.Head == u.last // the forge took a commit after all that was replaced since
				s.count(u, e.Merged && judged)
			}
		}
	}
	return s
}

// find returns the place of a request that an older state knows, or -1 when it was opened anew since.
func (s State) find(u *Unit) int {
	return slices.IndexFunc(s.Units, func(o *Unit) bool { return o.Seq == u.Seq && o.Head == u.Head && o.Key == u.Key })
}

// count compares a shadow decision with what the person did. same: merged without a change.
func (s State) count(u *Unit, same bool) {
	t := s.Trust[u.Key]
	switch {
	case u.Would == nil || u.decided < t.since:
		return // nothing was predicted, or before the last revert
	case u.Ours && u.refusals < tries && same:
		return // the factory agrees with itself, perhaps with a merge whose answer got lost
	case *u.Would && same:
		t.Streak++
	case !*u.Would && !u.Merged:
		return // right, but it says nothing about whether good changes can merge alone
	default:
		t.Streak = 0
	}
	s.Trust[u.Key] = t
}

func (s State) revert(r audit.Record, practised bool) {
	for _, u := range s.Units {
		// A real revert can be reported before a sweep has seen the merge. It counts all the same.
		if u.Job != r.Job || (practised && !u.Merged) {
			continue
		}
		t := s.Trust[u.Key]
		if practised {
			t.Practised = true
		} else {
			t.Streak, t.since = 0, r.Seq
		}
		s.Trust[u.Key] = t
	}
}

// Record is ports.Env.Record.
type Record func(action, job string, detail any) error

// Always is the reason of a request that waits because of its class. place is what Where found, or "" when nobody
// knows it, as in an older log.
func Always(class, place string) string {
	reason := fmt.Sprintf("class %q always needs a person", class)
	if place != "" {
		reason += ": " + place
	}
	return reason
}

// Open handles a new request: it records it when a machine may have a say, and explains the
// decision. It never merges, because the CI of the forge has not run yet.
func Open(record Record, route, server, declared, level string, protected []string, o ports.Opened, diff []byte, origin *contract.Origin) (string, error) {
	return open(record, route, server, declared, level, protected, o, diff, origin, nil)
}

func open(record Record, route, server, declared, level string, protected []string, o ports.Opened, diff []byte, origin *contract.Origin, second *Second) (string, error) {
	class, place := Where(diff)
	if class == "" {
		class = declared
	}
	person := func(class string) bool {
		return class == "" || class == "unclassified" || slices.Contains(protected, class)
	}
	if level != "shadow" && level != "auto" && level != "auto_now" {
		if level != "propose" || !slices.Contains(protected, declared) {
			return "level propose: a person merges", nil
		}
		if !person(class) { // then only the class of the plan is the reason, and no line of the change
			class, place = declared, ""
		}
		return Always(class, place), nil
	}
	why := green(o.Evidence, o.Checks)
	reason := "level " + level + ": the merge decision follows when the CI of the forge ends"
	review := ""
	if level == "auto_now" {
		reason = "level auto_now: the factory merges when the CI of the forge passes and nothing speaks against it"
		review = reviewed(o.Evidence)
		if why == "" { // the word of a model is no check
			why = green(slices.DeleteFunc(slices.Clone(o.Evidence), func(e contract.Evidence) bool { return e.Name == "review" }), o.Checks)
		}
	} else {
		origin = nil
	}
	if person(class) {
		// It is recorded all the same, so that the other requests of the job wait for a person too.
		level, reason = "propose", Always(class, place)
	}
	d := Opened{Key: Key{route, class}, Level: level, Repo: o.Repo, ID: o.Request.ID, Head: o.Request.Head, Green: why == "", Why: why, Review: review, Origin: origin, Server: server, Place: place, Second: second}
	return reason, record("autonomy.opened", o.Job, d)
}

// green returns why the evidence is not enough, or "". Besides the patch check, at least one
// check must have run, and a skipped one is not a green one. names are the acceptance checks of the
// plan: each needs a passed entry, and the first one without it is the reason.
func green(ev []contract.Evidence, names []string) string {
	checks := 0
	for _, e := range ev {
		if e.Result != "passed" {
			return fmt.Sprintf("%s: %s", e.Name, e.Result)
		}
		if e.Name != "patch" {
			checks++
		}
	}
	for _, name := range names {
		// Every entry passed, or the loop above had returned. So it is enough that there is one.
		if !slices.ContainsFunc(ev, func(e contract.Evidence) bool { return e.Name == "plan: "+name }) {
			return fmt.Sprintf("plan: %s: no evidence", name)
		}
	}
	if checks == 0 {
		return "no check ran"
	}
	return ""
}

// reviewed returns what the review by a second model said, or "" when there was none or it was not good.
// No check of a ticket or a pack has this name: theirs begin with "plan: " or the name of the pack.
func reviewed(ev []contract.Evidence) string {
	for _, e := range ev {
		if e.Name == "review" && e.Result == "passed" {
			return cmp.Or(e.Summary, "passed")
		}
	}
	return ""
}

// Sweeper looks at open requests again: it records shadow decisions and their outcomes, and
// merges where auto is unlocked.
type Sweeper struct {
	Read      func() ([]audit.Record, error)
	Record    Record
	Forge     ports.Forge
	Config    *config.Config
	Route     config.Route
	Protected []string
	Test      bool                                   // count test data; only for tests
	Watch     bool                                   // record, and leave every merge to somebody else
	May       func(job, class string) ports.Decision // the last word before a merge; nil means yes
	// Now answers for a request at level auto_now, directly before the merge. nil means no.
	Now func(ctx context.Context, u *Unit) (reasons []string, against string, err error)
	// Second asks for a second review of a request, and Look says before that what would stop the merge anyway.
	Second func(ctx context.Context, u *Unit) (Review, error)
	Look   func(ctx context.Context, u *Unit) (against string, err error)
	// Quiet is how long no new check may have appeared, because a forge can learn of one late.
	Quiet time.Duration
}

// Sweep handles every open request of the route and returns one line for each thing it did.
func (s Sweeper) Sweep(ctx context.Context) ([]string, error) {
	recs, err := s.Read()
	if err != nil {
		return nil, err
	}
	var did []string
	var errs []error
	all := Replay(recs, s.Test)
	for _, u := range all.Units {
		// A merge of another route in the same repo without a known end holds this one back, so ask for it too.
		unclear := s.Route.MayMerge() == 2 && u.Ours && s.Here(u)
		if u.Route != RouteID(s.Config, s.Route) && !unclear || u.Done || !u.Ready {
			continue
		}
		line, err := s.one(ctx, u, all.Early(s.Config, u))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s in %s: %w", u.Job, u.Repo, err)) // the others still get their turn
		}
		if line != "" {
			did = append(did, fmt.Sprintf("%s in %s: %s", u.Job, u.Repo, line))
		}
	}
	return did, errors.Join(errs...)
}

func (s Sweeper) one(ctx context.Context, u *Unit, early bool) (string, error) {
	st, err := s.Forge.State(ctx, u.Repo, u.ID)
	if err != nil {
		return "", err
	}
	e := event{Route: u.Route, Repo: u.Repo, ID: u.ID, Head: st.Head}
	switch st.State {
	case "merged", "closed":
		e.Merged = st.State == "merged"
		return st.State, s.Record("autonomy.outcome", u.Job, e)
	case "open":
	default:
		return "", fmt.Errorf("the forge reports the unknown state %q", st.State)
	}
	if u.Route != RouteID(s.Config, s.Route) {
		return "", nil // only its own route may merge it
	}
	// The forge shows it open, so no try worked. The record says why a person has to merge, and frees the others.
	if !u.Failed() && !u.silent.IsZero() && time.Since(u.silent) > patience {
		u.gaveUp = true
		e.Head, e.Why, e.GaveUp = u.Head, u.failed(), true
		return "held back: " + e.Why, s.Record("autonomy.held", u.Job, e)
	}
	atOnce := u.Level == "auto_now" && s.Route.Level(u.Class, s.Protected) == "auto_now" || u.Second != nil && s.Route.MayMerge() == 2
	if atOnce && !s.Watch && !early {
		return s.now(ctx, u, st)
	}
	if u.Level == "propose" || st.Head != u.Head {
		return "", nil // a person changed the branch, so a person merges it
	}
	line := ""
	if u.Would == nil {
		switch st.CI {
		case "passed", "failed":
		default:
			return "", nil // still running, or the repo has no CI: never green
		}
		e.Would, e.Why = u.Green && st.CI == "passed", u.Why
		if st.CI == "failed" {
			e.Why = "the CI of the forge failed"
		}
		if err := s.Record("autonomy.decision", u.Job, e); err != nil {
			return "", err
		}
		line = fmt.Sprintf("would merge: %t", e.Would)
	}
	if s.Watch || u.Failed() || u.Level == "shadow" || s.Route.Level(u.Class, s.Protected) != "auto" || slices.Contains(s.Protected, u.Class) || u.Siblings != 1 || st.CI != "passed" {
		return line, nil
	}
	// Read again: a revert, or the decision above, may be newer than the start of this sweep.
	recs, err := s.Read()
	if err != nil {
		return line, err
	}
	now := Replay(recs, s.Test)
	i := now.find(u)
	if i < 0 || now.Units[i].Done || now.Units[i].Siblings != 1 || now.Units[i].Would == nil || !*now.Units[i].Would || !now.Trust[u.Key].Unlocked() ||
		s.Route.MayMerge() == 2 && now.Locked(s.Config, s.Route) != nil { // a project that merges at once goes back as a whole
		return line, nil
	}
	if why := objection(st); why != "" { // trust is no answer to a person who said no to this request
		return "held back: " + why, nil
	}
	if s.May != nil {
		if d := s.May(u.Job, u.Class); !d.Allow {
			return "held back: " + d.Reason, nil // the next sweep asks again
		}
	}
	return s.merge(ctx, u, nil)
}

// merge records why, merges exactly the judged commit, and records how it went.
func (s Sweeper) merge(ctx context.Context, u *Unit, reasons []string) (string, error) {
	if reasons != nil { // the answers behind them get old while the forge makes the factory wait
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, 30*time.Second)
		defer stop()
	}
	ev := event{Route: u.Route, Repo: u.Repo, ID: u.ID, Head: u.Head, Reasons: reasons, Second: u.Reviewed}
	if err := s.Record("autonomy.merging", u.Job, ev); err != nil {
		return "", err
	}
	ev.Reasons, ev.Second = nil, nil
	if err := s.Forge.Merge(ctx, u.Repo, u.ID, u.Head); err != nil {
		ev.Why, ev.NotAsked = err.Error(), errors.Is(err, ports.ErrNotAsked)
		ev.Unanswered = !ev.NotAsked && !errors.Is(err, ports.ErrRefused)
		line := "merge refused by the forge"
		if ev.NotAsked || ev.Unanswered {
			line = "not merged, the next look tries again"
		}
		return line, errors.Join(err, s.Record("autonomy.merge_failed", u.Job, ev))
	}
	ev.Merged = true
	return "merged", s.Record("autonomy.outcome", u.Job, ev)
}

// ErrNoUnit says that a revert of this job changes no trust.
var ErrNoUnit = errors.New("no such request was opened at level shadow or auto")

// Revert records that the merged change of a job was taken back. practised says that it was a
// planned exercise; anything else puts the class of the job back to shadow.
func Revert(recs []audit.Record, record Record, job string, practised bool) error {
	known, merged := false, false
	for _, u := range Replay(recs, false).Units {
		known, merged = known || u.Job == job, merged || u.Job == job && u.Merged
	}
	switch {
	case !known:
		return fmt.Errorf("job %s: %w", job, ErrNoUnit)
	case practised && !merged:
		return fmt.Errorf("job %s: an exercise counts for a merged change, and the log shows this one as not merged. After the merge run `proofmill autonomy`, then repeat this command", job)
	}
	return record("autonomy.revert", job, revert{Practised: practised})
}
