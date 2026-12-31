package order

import (
	"cmp"
	"slices"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// Sources of a relation.
const (
	Person = "person"
	Files  = "files"
)

// passedOver is how often others may start before a ticket that is ready. Then it goes first.
const passedOver = 5

// Wait is one reason why a ticket does not start.
type Wait struct {
	For    string // the key of another ticket, or "" for a person
	Why    string
	Source string // Person or Files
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
	Parallel int // limits.parallel
	Underway []Ticket
	Next     []Ticket // would start now, all at once, the first one first
	Ready    []Ticket // waits for nothing but a free place
	Waiting  []Ticket
	NoPlan   []Ticket // its files are not known, so it has no place in the order yet
	Pairs    []Pair
}

// Make compares the open tickets of the log. now only decides whether a silent job still runs.
func Make(recs []audit.Record, c *config.Config, now time.Time) (*Order, error) {
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, err
	}
	o := &Order{Parallel: int(c.Limit("parallel"))}
	free := o.Parallel
	needed, passes := map[*ticket]int{}, map[*ticket]int{}
	var under, rest []*ticket
	for _, t := range ts.all {
		switch {
		case t.underway():
			under = append(under, t)
		case t.state == waiting:
			rest = append(rest, t)
			passes[t] = ts.passes(t)
			for u := range ts.reach(t, stillOpen) {
				if u != t {
					needed[u]++
				}
			}
		}
	}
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
		waits[t] = append(ts.held(t), ts.needWaits(t)...)
		for _, u := range under {
			waits[t] = ts.after(waits[t], t, u)
		}
	}
	// ponytail: a folder in a plan counts like one file, because the log does not say what is in it.
	slices.SortStableFunc(rest, func(a, b *ticket) int {
		first := func(t *ticket) int { return min(passes[t]/passedOver, 1) }
		return cmp.Or(cmp.Compare(first(b), first(a)), cmp.Compare(needed[b], needed[a]), cmp.Compare(len(a.areas), len(b.areas)), older(a, b))
	})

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

// reach returns the tickets that t needs, also through others, as far as counts allows. t itself is in it
// only when it is part of a circle.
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
	return !slices.ContainsFunc(ts.all, func(u *ticket) bool {
		return u != t && u != x && slices.ContainsFunc(u.spans, func(s span) bool { return s.covers(at) }) && ts.touch(t.areas, u.areas)
	})
}
