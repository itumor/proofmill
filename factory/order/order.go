package order

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/scheduler"
)

// Sources of a relation.
const (
	Person = "person"
	Files  = "files"
	Model  = "model"
)

// passedOver is how often others may start before a ticket that is ready. Then it goes first.
const passedOver = 5

// Wait is one reason why a ticket does not start.
type Wait struct {
	For    string // the key of another ticket, or "" for a person
	Why    string
	Source string // Person, Files or Model
}

// Ticket is one that is under way or still to come.
type Ticket struct {
	Key      string
	Running  bool // it works now; otherwise its request is open
	NeededBy int  // open tickets that wait for its merge, also through others
	Size     int  // files and folders of its plan
	Passed   int  // tickets that started while this one was ready
	Waits    []Wait
}

// Pair is two waiting tickets that change the same place. They run one after the other, in either order.
type Pair struct{ A, B, Why string }

// Order is what the relations of the open tickets say.
type Order struct {
	Parallel int      // limits.parallel
	Starts   []string // the projects whose jobs start in this order; the others only show it
	Underway []Ticket
	Next     []Ticket // would start now, all at once, the first one first
	Ready    []Ticket // waits for nothing but a free place
	Waiting  []Ticket
	NoPlan   []Ticket // its files are not known, so it has no place in the order yet
	Pairs    []Pair
	Places   *control.Places // of a running factory whose projects work side by side; nil: nobody shares places
}

// Make compares the open tickets of the log. now only decides whether a silent job still runs.
func Make(recs []audit.Record, c *config.Config, now time.Time) (*Order, error) {
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, err
	}
	o := &Order{Parallel: int(c.Limit("parallel"))}
	for _, r := range c.Routes {
		if r.Orchestrate {
			o.Starts = append(o.Starts, results.Name(r))
		}
	}
	free := o.Parallel
	var under []*ticket
	for _, t := range ts.all {
		if t.underway() {
			under = append(under, t)
		}
	}
	ts.relate(now)
	rest, needed, passes := ts.line()
	entry := func(t *ticket, waits []Wait) Ticket {
		return Ticket{Key: t.key, Running: t.state == running, NeededBy: needed[t], Size: len(t.areas), Passed: passes[t], Waits: waits}
	}
	for _, t := range under {
		if t.state == running {
			free--
		}
		o.Underway = append(o.Underway, entry(t, nil))
	}

	waits := map[*ticket][]Wait{}
	for _, t := range rest {
		waits[t] = slices.Concat(ts.held(t), ts.needWaits(t), ts.bondWaits(t))
		for _, u := range under {
			waits[t] = ts.after(waits[t], t, u)
		}
	}

	var chosen []*ticket // hold their place from now on, also when no parallel place is free yet
	for _, t := range rest {
		if len(t.areas) == 0 || len(waits[t]) > 0 {
			continue
		}
		for _, u := range chosen {
			waits[t] = ts.after(waits[t], t, u)
		}
		if len(waits[t]) > 0 {
			continue
		}
		chosen = append(chosen, t)
		if len(o.Next) < free {
			o.Next = append(o.Next, entry(t, nil))
		} else {
			o.Ready = append(o.Ready, entry(t, nil))
		}
	}
	var later []*ticket
	for _, t := range rest {
		switch {
		case slices.Contains(chosen, t):
			continue
		case len(t.areas) == 0:
			o.NoPlan = append(o.NoPlan, entry(t, waits[t]))
			continue
		}
		for _, u := range chosen { // it may wait for something else too
			waits[t] = ts.after(waits[t], t, u)
		}
		for _, u := range later {
			if ts.touch(u.areas, t.areas) && !ts.reach(u, stillOpen)[t] && !ts.reach(t, stillOpen)[u] {
				o.Pairs = append(o.Pairs, Pair{u.key, t.key, ts.both(u, t)})
			}
		}
		later = append(later, t)
		o.Waiting = append(o.Waiting, entry(t, waits[t]))
	}
	return o, nil
}

// line returns the waiting tickets, the one that goes first before all others, with how many open tickets need
// each one and how often it was passed over.
func (ts *tickets) line() (rest []*ticket, needed, passes map[*ticket]int) {
	needed, passes = map[*ticket]int{}, map[*ticket]int{}
	for _, t := range ts.all {
		if t.state != waiting {
			continue
		}
		rest = append(rest, t)
		passes[t] = ts.passes(t)
		for u := range ts.reach(t, stillOpen) {
			if u != t {
				needed[u]++
			}
		}
	}
	// ponytail: a folder in a plan counts like one file, because the log does not say what is in it.
	slices.SortStableFunc(rest, func(a, b *ticket) int {
		first := func(t *ticket) int { return min(passes[t]/passedOver, 1) }
		return cmp.Or(cmp.Compare(first(b), first(a)), cmp.Compare(needed[b], needed[a]), cmp.Compare(len(a.areas), len(b.areas)), older(a, b))
	})
	return rest, needed, passes
}

// Patience is how long a ticket that could start, and does not, holds the ones behind it. The orchestrator
// offers a waiting ticket again within a few minutes. One that nobody offers any more must not hold others for ever.
const Patience = 10 * time.Minute

// Start is the answer to the question whether one ticket may start now.
type Start struct {
	Waits  []Wait // empty: it may start
	Person bool   // only a person can end one of these waits

	// Merged are the tickets whose merge changed Files of the plan after the planner began with it.
	Merged, Files []string
}

// MayStart says whether the ticket key may start now. labels and areas ("repo:file" of its plan) are those that
// it has now, because the log may know older ones. Unlike in Make, a ticket that works holds others only
// once the log says that its plan was let through: until then it asks this question too.
func MayStart(recs []audit.Record, c *config.Config, now time.Time, key string, labels, areas []string) (*Start, error) {
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(ts.all, func(t *ticket) bool { return t.key == key })
	if i < 0 {
		i = len(ts.all)
		ts.all = append(ts.all, &ticket{key: key, began: now})
	}
	t := ts.all[i]
	ts.byKey[strings.ToLower(key)] = t
	for _, state := range t.requests {
		if state == "open" { // its files are its own already
			return &Start{}, nil
		}
	}
	var under []*ticket
	for _, u := range ts.all {
		switch {
		case u == t:
			u.state, u.person, u.needs, u.areas = waiting, "", afterKeys(labels), areas
			u.same, u.free = labelKeys(labels, sameLabel), labelKeys(labels, freeLabel)
			if u.planned.IsZero() {
				u.planned = now
			}
		case u.state == running && u.now() == nil:
			u.state = waiting
		case u.underway():
			under = append(under, u)
		}
	}

	ts.relate(now)

	s := &Start{Waits: ts.held(t)}
	s.Person = len(s.Waits) > 0
	for _, w := range ts.needWaits(t) {
		u := ts.find(w.For)
		if u == t { // held has said it already
			continue
		}
		s.Person = s.Person || u == nil || u.state == failed || u.state == closed
		s.Waits = append(s.Waits, w)
	}
	s.Waits = append(s.Waits, ts.bondWaits(t)...)
	for _, u := range under {
		s.Waits = ts.after(s.Waits, t, u)
	}
	rest, _, _ := ts.line()
	var chosen []*ticket // would start before t
	for _, u := range rest[:slices.Index(rest, t)] {
		free := u.person == "" && len(u.areas) > 0 && !u.planned.IsZero() && len(ts.held(u)) == 0 && len(ts.needWaits(u)) == 0 && len(ts.bonds[u]) == 0 &&
			now.Sub(ts.since(u, now)) < Patience
		for _, x := range slices.Concat(under, chosen) {
			free = free && !ts.touch(u.areas, x.areas)
		}
		if free {
			chosen = append(chosen, u)
			s.Waits = ts.after(s.Waits, t, u)
		}
	}
	ts.outdated(t, s)
	return s, nil
}

// since is when the last thing ended that held t, as far as the log knows it: a ticket with its files, a
// ticket for which a label or the model let it wait, the time of such a relation, or its own last step.
func (ts *tickets) since(t *ticket, now time.Time) time.Time {
	last := t.heard
	later := func(at time.Time) {
		if at.After(last) {
			last = at
		}
	}
	for _, u := range ts.all {
		if u == t || !ts.tied(t, u) && !ts.touch(t.areas, u.areas) {
			continue
		}
		for _, s := range u.spans {
			later(s.to)
		}
		if u.state == merged || u.state == closed {
			later(u.ended) // the factory often sees it later than it was
		}
	}
	for _, x := range ts.said {
		if end := ts.first[pair(x.waits, x.on)].Add(Trust); x.waits == t && !end.After(now) {
			later(end)
		}
	}
	return last
}

// outdated puts into s which merges changed files of the plan of t since the planner began with it. A document
// counts too: it holds nobody, but the plan was made for its old text.
func (ts *tickets) outdated(t *ticket, s *Start) {
	if t.thought.IsZero() {
		return
	}
	for _, u := range ts.all {
		if u == t {
			continue
		}
		found := false
		for _, l := range u.landed {
			if !l.at.After(t.thought) {
				continue
			}
			for _, area := range u.changes(l.repo) {
				if !slices.ContainsFunc(t.areas, func(a string) bool {
					yes, _ := scheduler.Overlap(nil, []string{a}, []string{area})
					return yes || strings.EqualFold(a, area)
				}) {
					continue
				}
				found = true
				if _, file, _ := strings.Cut(area, ":"); !slices.Contains(s.Files, file) {
					s.Files = append(s.Files, file)
				}
			}
		}
		if found {
			s.Merged = append(s.Merged, u.key)
		}
	}
}

// changes returns the areas that the last change of t in repo touched. An older log does not say it, and then the plan counts.
func (t *ticket) changes(repo string) (areas []string) {
	for _, f := range t.changed[repo] {
		areas = append(areas, repo+":"+f)
	}
	if len(areas) > 0 {
		return areas
	}
	return slices.DeleteFunc(slices.Clone(t.areas), func(a string) bool { return !strings.HasPrefix(a, repo+":") })
}

// Reason says in one line for what the ticket waits.
func (s *Start) Reason() string {
	var out []string
	for _, w := range s.Waits {
		if w.For == "" {
			out = append(out, w.Why)
		} else {
			out = append(out, "waits for "+w.For+": "+w.Why)
		}
	}
	return results.Plain(strings.Join(out, "; "))
}

// Outdated says in one line why the plan is not right any more, or "".
func (s *Start) Outdated() string {
	if len(s.Merged) == 0 {
		return ""
	}
	return results.Plain(fmt.Sprintf("the merge of %s changed %s", some(s.Merged), some(s.Files)))
}

// after adds that t waits for the files of u, unless it waits for u already: a person counts before the files.
func (ts *tickets) after(waits []Wait, t, u *ticket) []Wait {
	if slices.ContainsFunc(waits, func(w Wait) bool { return w.For == u.key }) || !ts.touch(t.areas, u.areas) {
		return waits
	}
	return append(waits, Wait{u.key, ts.both(t, u), Files})
}

// held returns what only a person can end: a decision about the ticket itself, or a circle of labels.
func (ts *tickets) held(t *ticket) (waits []Wait) {
	if t.person != "" {
		waits = append(waits, Wait{"", t.person, Person})
	}
	mine := ts.reach(t, stillOpen)
	if !mine[t] {
		return waits
	}
	var circle []string
	for _, u := range ts.all {
		if mine[u] && ts.reach(u, stillOpen)[t] {
			circle = append(circle, u.key)
		}
	}
	why := list(circle) + " wait for each other in a circle, so take one of their after: labels away"
	if len(circle) == 1 {
		why = t.key + " waits for itself, so take its after: label away"
	}
	return append(waits, Wait{"", why, Person})
}

// needWaits returns the after labels of t that hold it. Only a merge ends such a wait.
func (ts *tickets) needWaits(t *ticket) (waits []Wait) {
	for _, key := range t.needs {
		w := Wait{key, "label " + afterLabel + key, Person}
		if u := ts.find(key); u == nil {
			w.Why += ", unknown: the log has no such ticket"
		} else if u.state == merged {
			continue
		} else {
			w.For = u.key
			switch u.state {
			case failed:
				w.Why += ", which failed, and only its merge ends this"
			case closed:
				w.Why += ", which was closed without a merge, and only its merge ends this"
			}
		}
		waits = append(waits, w)
	}
	return waits
}

// stillOpen says whether the needs of t still count. One that is under way waits for nothing any more.
func stillOpen(t *ticket) bool { return t.state != merged && !t.underway() }

// reach returns the tickets that t needs, or for which relate lets it wait, also through others, as far as counts
// allows. t itself is in it only when it is part of a circle.
func (ts *tickets) reach(t *ticket, counts func(*ticket) bool) map[*ticket]bool {
	out := map[*ticket]bool{}
	todo := []*ticket{t}
	for len(todo) > 0 {
		at := todo[0]
		todo = todo[1:]
		if !counts(at) {
			continue
		}
		for _, key := range at.needs {
			if u := ts.find(key); u != nil && !out[u] {
				out[u] = true
				todo = append(todo, u)
			}
		}
		for _, b := range ts.bonds[at] {
			if !out[b.on] {
				out[b.on] = true
				todo = append(todo, b.on)
			}
		}
	}
	return out
}

// passes counts the tickets that began to write while t was ready. It comes from the log alone, so a restart
// does not change it.
func (ts *tickets) passes(t *ticket) (n int) {
	if t.state != waiting || t.planned.IsZero() || t.person != "" {
		return 0
	}
	for _, x := range ts.all {
		if x != t && slices.ContainsFunc(x.spans, func(s span) bool { return s.from.After(t.planned) && ts.ready(t, x, s.from) }) {
			n++
		}
	}
	return n
}

// ready says whether nothing but the start of x held t at that time.
func (ts *tickets) ready(t, x *ticket, at time.Time) bool {
	for _, key := range t.needs {
		if u := ts.find(key); u == nil || u.state != merged || u.merged.After(at) {
			return false
		}
	}
	if ts.boundAt(t, at) {
		return false
	}
	return !slices.ContainsFunc(ts.all, func(u *ticket) bool {
		return u != t && u != x && slices.ContainsFunc(u.spans, func(s span) bool { return s.covers(at) }) && ts.touch(t.areas, u.areas)
	})
}
