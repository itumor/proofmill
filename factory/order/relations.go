package order

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

// Kinds of a relation that a model names.
const (
	Needs  = "needs"  // the ticket needs the result of the other one
	Needed = "needed" // the other one needs the result of the ticket, so the other one waits
	Same   = "same"   // both want the same thing, so the younger one waits
)

// Compared is the action of the record with what a model said about a ticket and the other open ones.
const Compared = "relations"

// Trust is how long a relation of the model holds a ticket at most, from the first time that the pair was named.
const Trust = 24 * time.Hour

// How many characters a quote has. A shorter one stands in nearly every ticket, and nobody reads a longer one.
const (
	minQuote = 8
	MaxQuote = 300
)

// Relation is what the model says about the ticket that it was asked for and another one.
type Relation struct {
	Kind   string `json:"kind"`
	Ticket string `json:"ticket"` // the key of the other one
	Quote  string `json:"quote"`  // from the text of the ticket that would wait
}

// Why says in the reason of a waiting ticket what the relation is.
func (r Relation) Why() string {
	what := "needs it"
	if r.Kind == Same {
		what = "both want the same thing"
	}
	return what + `, the ticket says "` + flat(r.Quote) + `"`
}

// Answer is the detail of a record with the action Compared.
type Answer struct {
	Text      string     `json:"text_sha256"` // of the ticket, see contract.TextHash
	Compared  int        `json:"compared"`    // with so many tickets
	Relations []Relation `json:"relations"`
	Dropped   int        `json:"dropped,omitempty"` // relations without a quote that stands in the ticket
	Model     string     `json:"model,omitempty"`
	Failed    string     `json:"failed,omitempty"` // why there is no answer
}

// Other is an open ticket whose text the log has.
type Other struct {
	Key, Title, Body string
	Older            bool // it came before the ticket in question
}

// Others returns the tickets with which a model can compare the ticket key. done says that it was asked about this
// text before.
func Others(recs []audit.Record, c *config.Config, now time.Time, key, title, body string) (others []Other, done bool, err error) {
	text := contract.TextHash(title, body)
	for _, r := range recs {
		var a Answer
		if r.Job == key && r.Action == Compared && json.Unmarshal(r.Detail, &a) == nil && a.Text == text {
			return nil, true, nil
		}
	}
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, false, err
	}
	t := ts.find(key)
	if t == nil {
		return nil, false, nil
	}
	for _, u := range ts.all {
		if u != t && u.unfinished() && u.title+u.body != "" {
			others = append(others, Other{u.key, u.title, u.body, older(u, t) < 0})
		}
	}
	return others, false, nil
}

// flat makes one line of a text, because a quote may break it elsewhere.
func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// Proven says whether a quote stands word for word in a ticket and is long enough to mean something.
func Proven(quote, title, body string) bool {
	quote = flat(quote)
	n := utf8.RuneCountInString(quote)
	return n >= minQuote && n <= MaxQuote && strings.Contains(flat(title)+"\n"+flat(body), quote)
}

// said is a relation of the model whose quote stood in the ticket when it was named.
type said struct {
	Relation
	by, waits, on *ticket
}

// bond lets a ticket wait for another one, besides the after labels and the files.
type bond struct {
	on          *ticket
	why, source string
}

// unfinished says that the end of the ticket is still to come, so others can wait for it.
func (t *ticket) unfinished() bool { return t.state == waiting || t.underway() }

// inTurn returns which of two tickets with the same wish waits, and for which one.
func inTurn(a, b *ticket) (waits, on *ticket) {
	if older(a, b) < 0 {
		return b, a
	}
	return a, b
}

// hear takes what the model said about t. Its newest answer counts, but the time of a pair runs from the first one.
func (ts *tickets) hear(t *ticket, own map[string]*ticket, r audit.Record) {
	var a Answer
	json.Unmarshal(r.Detail, &a) // what does not fit stays empty
	ts.said = slices.DeleteFunc(ts.said, func(s said) bool { return s.by == t })
	for _, x := range a.Relations {
		u := own[x.Ticket]
		if u == nil || u == t {
			continue
		}
		s := said{Relation: x, by: t, waits: t, on: u}
		switch x.Kind {
		case Needs:
		case Needed: // u may have been compared before t had a plan, and is not asked again
			s.waits, s.on = u, t
		case Same:
			s.waits, s.on = inTurn(t, u)
		default:
			continue
		}
		if !Proven(x.Quote, s.waits.title, s.waits.body) {
			continue
		}
		if _, known := ts.first[pair(t, u)]; !known {
			at, _ := time.Parse(time.RFC3339Nano, r.At)
			ts.first[pair(t, u)] = at
		}
		ts.said = append(ts.said, s)
	}
}

// pair names two tickets in either order.
func pair(a, b *ticket) [2]string {
	return [2]string{min(a.key, b.key), max(a.key, b.key)}
}

// counts says whether a relation of the model held its ticket at that time, as far as the relation itself goes:
// the text still has the quote, no person removed it, and it is not too old.
func (ts *tickets) counts(s said, at time.Time) bool {
	from := ts.first[pair(s.waits, s.on)]
	return !at.Before(from) && at.Before(from.Add(Trust)) && Proven(s.Quote, s.waits.title, s.waits.body) &&
		!names(s.waits.free, s.on) && !names(s.on.free, s.waits)
}

func names(keys []string, t *ticket) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, t.key) })
}

// relate finds which tickets wait because of a same label or the model. The labels of a person go first, and what
// would close a circle is dropped, so nobody waits for ever. It needs the state and the labels of now.
func (ts *tickets) relate(now time.Time) {
	ts.bonds = map[*ticket][]bond{}
	add := func(t, on *ticket, why, source string) {
		if !stillOpen(t) || !on.unfinished() || names(t.needs, on) || ts.reach(on, stillOpen)[t] ||
			slices.ContainsFunc(ts.bonds[t], func(b bond) bool { return b.on == on }) {
			return
		}
		ts.bonds[t] = append(ts.bonds[t], bond{on, why, source})
	}
	for _, t := range ts.all {
		for _, key := range t.same {
			u := ts.find(key)
			if u == nil || u == t {
				continue
			}
			why := "label " + sameLabel + key
			waits, on := inTurn(t, u)
			if waits != t {
				why += " of " + t.key
			}
			add(waits, on, why, Person)
		}
	}
	list := slices.Clone(ts.said)
	slices.SortStableFunc(list, func(a, b said) int { // those of the same time stay as the log has them, so no reason changes from look to look
		return ts.first[pair(a.waits, a.on)].Compare(ts.first[pair(b.waits, b.on)])
	})
	for _, s := range list {
		if ts.counts(s, now) {
			add(s.waits, s.on, s.Why(), Model)
		}
	}
}

// bondWaits returns the waits of t that relate found.
func (ts *tickets) bondWaits(t *ticket) (waits []Wait) {
	for _, b := range ts.bonds[t] {
		waits = append(waits, Wait{b.on.key, b.why, b.source})
	}
	return waits
}

// tied says whether a label or the model ever let t wait for u.
func (ts *tickets) tied(t, u *ticket) bool {
	if names(t.needs, u) || slices.ContainsFunc(ts.said, func(s said) bool { return s.waits == t && s.on == u }) {
		return true
	}
	waits, _ := inTurn(t, u)
	return waits == t && (names(t.same, u) || names(u.same, t))
}

// boundAt says whether a same label or the model held t at an earlier time.
func (ts *tickets) boundAt(t *ticket, at time.Time) bool {
	return slices.ContainsFunc(ts.all, func(u *ticket) bool {
		if u == t || !ts.tied(t, u) || u.overAt(at) {
			return false
		}
		return !names(t.needs, u) && (names(t.same, u) || names(u.same, t)) ||
			slices.ContainsFunc(ts.said, func(s said) bool { return s.waits == t && s.on == u && ts.counts(s, at) })
	})
}

// overAt says whether the ticket had ended at an earlier time.
func (t *ticket) overAt(at time.Time) bool {
	switch t.state {
	case merged:
		return !t.merged.After(at)
	case closed:
		return !t.ended.After(at)
	case failed:
		return !t.heard.After(at)
	}
	return false
}

// Twin is a merged ticket that wanted the same thing as another one.
type Twin struct {
	Key      string    `json:"ticket"`
	Requests []string  `json:"requests"` // the merged ones, sorted
	Merged   time.Time `json:"-"`        // the last of them
}

// Twins returns the tickets for which the ticket key had to wait because both want the same thing, and whose requests
// were merged after the planner began with its plan, the first merge first. labels are those that it has now. An open
// request of the ticket itself means that its work is done, so there is none then.
func Twins(recs []audit.Record, c *config.Config, now time.Time, key string, labels []string) (twins []Twin, err error) {
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, err
	}
	t := ts.find(key)
	if t == nil || t.thought.IsZero() {
		return nil, nil
	}
	for _, state := range t.requests {
		if state == "open" {
			return nil, nil
		}
	}
	t.same, t.free = labelKeys(labels, sameLabel), labelKeys(labels, freeLabel)
	for _, u := range ts.all {
		if u == t || u.state != merged || len(u.landed) == 0 { // one that was solved itself has no merge
			continue
		}
		at := u.merged
		if u.ended.Before(at) { // the forge may have another clock, and no merge is still to come
			at = u.ended
		}
		if !at.After(t.thought) || !ts.wantSame(t, u, at) {
			continue
		}
		w := Twin{Key: u.key, Merged: at}
		for url, state := range u.requests {
			if state == "merged" {
				w.Requests = append(w.Requests, url)
			}
		}
		slices.Sort(w.Requests)
		twins = append(twins, w)
	}
	slices.SortStableFunc(twins, func(a, b Twin) int { return a.Merged.Compare(b.Merged) })
	return twins, nil
}

// wantSame says whether t had to wait for u until its merge because a label or the model says that both want the same
// thing. The model may have named the two only after the merge, because the log learns about a merge later.
func (ts *tickets) wantSame(t, u *ticket, merged time.Time) bool {
	if waits, _ := inTurn(t, u); waits != t {
		return false
	}
	if names(t.same, u) || names(u.same, t) {
		return true
	}
	if first := ts.first[pair(t, u)]; first.After(merged) {
		merged = first
	}
	return slices.ContainsFunc(ts.said, func(s said) bool {
		return s.Kind == Same && s.waits == t && s.on == u && ts.counts(s, merged)
	})
}
