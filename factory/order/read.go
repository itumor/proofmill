// Package order finds which tickets depend on each other or change the same place, and in which order they
// run. It is a pure function of the audit log, the settings and the time: it starts nothing, holds nothing and
// writes nothing. `proofmill order` shows what it returns, and the router asks it for a route with orchestrate.
package order

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/scheduler"
)

type state int

const (
	waiting state = iota // it has no request and does not work, so a run may start it
	running              // it works, and takes one of the parallel places
	open                 // its request waits for a merge, which takes no place
	merged
	closed // without a merge
	failed
)

// span is a time in which a ticket was under way. An empty end means that it still is.
type span struct{ from, to time.Time }

func (s span) covers(at time.Time) bool {
	return !s.from.After(at) && (s.to.IsZero() || at.Before(s.to))
}

type conflict struct {
	from, at time.Time // it comes from a merge between the two
	repo     string
	files    []string // empty when git solved it alone
}

// landing is a merge into a repo.
type landing struct {
	repo string
	at   time.Time
}

type ticket struct {
	key       string
	state     state
	areas     []string // "repo:file" of the plan
	needs     []string // the keys of its after labels
	title     string   // with body the text of the last plan; empty when the log leaves it out
	body      string
	same      []string // the keys of its same labels
	free      []string // the keys of its free labels
	person    string   // what only a person can do before it runs
	began     time.Time
	planned   time.Time // since then it can run, as far as the ticket itself goes
	merged    time.Time
	spans     []span
	conflicts []conflict
	heard     time.Time           // its last record
	thought   time.Time           // when the planner began with the last plan
	changed   map[string][]string // by repo: the files of its last change that passed
	landed    []landing
	ended     time.Time         // when the log heard of the last merge or close of a request
	requests  map[string]string // the state of each one by its address, as far as the forge said it

	// While the log is read.
	asks      time.Time // when the run began, or when its old plan was dropped
	labels    []string  // the needs that the last plan named
	last      string    // the last end of a run, such as "waiting"
	reason    string
	after     bool // an after label gave that end
	asked     bool // the plan waits for a person
	live      bool
	requested bool
	solved    time.Time // when the last conflict that was solved began
}

func (t *ticket) underway() bool { return t.state == running || t.state == open }

// tickets is everything that the log knows, in the order in which the tickets came.
type tickets struct {
	all    []*ticket
	byKey  map[string]*ticket      // in lower case, because a label may be written in any case
	shared any                     // features.scheduler.shared
	said   []said                  // what a model said and could quote, the newest answer about each ticket
	first  map[[2]string]time.Time // when the model named a pair for the first time
	bonds  map[*ticket][]bond      // the waits for others that relate found
}

func (ts *tickets) find(key string) *ticket { return ts.byKey[strings.ToLower(key)] }

func read(recs []audit.Record, c *config.Config, now time.Time) (*tickets, error) {
	ts := &tickets{byKey: map[string]*ticket{}, first: map[[2]string]time.Time{}, shared: c.Feature("scheduler").Settings["shared"]}
	if _, err := scheduler.Overlap(ts.shared, nil, nil); err != nil { // checked once, so that touch cannot fail
		return nil, err
	}
	jobs := results.Of(recs, c, now)
	own := map[string]*ticket{} // a job is called exactly so
	for _, j := range jobs {
		own[j.Key] = &ticket{key: j.Key, began: j.Began, changed: map[string][]string{}, requests: map[string]string{}}
	}
	for _, r := range recs {
		if t := own[r.Job]; t != nil {
			t.take(r)
			if r.Action == Compared {
				ts.hear(t, own, r)
			}
		}
	}
	for _, j := range jobs {
		t := own[j.Key]
		t.settle(j)
		ts.all = append(ts.all, t)
	}
	slices.SortStableFunc(ts.all, older)
	for _, t := range ts.all {
		ts.byKey[strings.ToLower(t.key)] = t
	}
	return ts, nil
}

func older(a, b *ticket) int {
	if n := a.began.Compare(b.began); n != 0 {
		return n
	}
	return strings.Compare(a.key, b.key)
}

// take reads one record of the ticket. What does not fit stays empty, because another version may have written it.
func (t *ticket) take(r audit.Record) {
	at, _ := time.Parse(time.RFC3339Nano, r.At)
	t.heard = at
	var d struct {
		Allow, Approve, After bool
		Plan                  contract.Plan
		Ticket                *contract.Ticket
		Repo                  string
		Files                 []string
		Result                struct {
			Requests []string
			Reason   string
		}
	}
	json.Unmarshal(r.Detail, &d)
	switch r.Action {
	case "gate.start":
		t.asks = at
		if d.Allow { // it got past its labels
			t.live, t.after, t.needs = true, false, t.labels
		}
	case "replan":
		t.asks = at
	case "round":
		var n struct{ Refused string }
		json.Unmarshal(r.Detail, &n)
		if n.Refused == "" {
			t.changed[d.Repo] = d.Files
		}
	case "request.state":
		var q struct {
			URL, State string
			Reverts    bool
			MergedAt   time.Time `json:"merged_at"`
		}
		json.Unmarshal(r.Detail, &q)
		if q.State == "merged" || q.State == "closed" {
			t.ended = at
		}
		if q.State == "merged" {
			when := at // the forge may have another clock, and nobody plans after a merge that is still to come
			if !q.MergedAt.IsZero() && q.MergedAt.Before(at) {
				when = q.MergedAt
			}
			t.landed = append(t.landed, landing{d.Repo, when})
		}
		if !q.Reverts {
			t.requests[q.URL] = q.State
		}
	case "autonomy.outcome":
		var o struct{ Merged bool }
		json.Unmarshal(r.Detail, &o)
		t.ended = at
		if o.Merged && !slices.ContainsFunc(t.landed, func(l landing) bool { return l.repo == d.Repo }) {
			t.landed = append(t.landed, landing{d.Repo, at})
		}
	case "plan":
		t.areas, t.asked, t.thought = nil, false, t.asks
		t.title, t.body = "", ""
		for _, c := range d.Plan.Changes {
			for _, f := range c.Files {
				t.areas = append(t.areas, c.Repo+":"+f)
			}
		}
		if d.Ticket != nil { // it is left out when its text has a secret
			t.title, t.body = d.Ticket.Title, d.Ticket.Body
			t.labels, t.same, t.free = afterKeys(d.Ticket.Labels), labelKeys(d.Ticket.Labels, sameLabel), labelKeys(d.Ticket.Labels, freeLabel)
			t.needs = t.labels
		}
		if t.planned.IsZero() {
			t.planned = at
		}
		if t.thought.IsZero() {
			t.thought = at
		}
	case "approval.wanted":
		t.asked, t.live = true, false
	case "approval.answer":
		if t.asked = false; d.Approve {
			t.planned = at
		}
	case "gate.plan":
		if d.Allow {
			t.asked, t.live = false, true
			if t.now() == nil {
				t.spans = append(t.spans, span{from: at})
			}
		}
	case "conflict.found":
		c := conflict{from: t.solved, at: at, repo: d.Repo, files: d.Files}
		if c.from.IsZero() {
			if c.from = t.planned; t.now() != nil {
				c.from = t.now().from
			}
		}
		t.conflicts = append(t.conflicts, c)
	case "conflict.solved":
		if n := len(t.conflicts); n > 0 {
			t.solved = t.conflicts[n-1].at
		}
	default:
		end, ok := strings.CutPrefix(r.Action, "job.")
		if !ok {
			return
		}
		t.live, t.last, t.reason, t.after = false, end, d.Result.Reason, d.After
		for _, u := range d.Result.Requests {
			if t.requests[u] == "" {
				t.requests[u] = "open"
			}
		}
		t.requested = t.requested || len(d.Result.Requests) > 0 || end == "opened" || end == "exists"
		if keys, ok := strings.CutPrefix(t.reason, "waits for "); ok && t.after && end == "waiting" {
			t.needs = strings.Split(keys, " and ") // newer than the labels of any plan
		}
		if t.requested {
			return
		}
		switch end {
		case "failed", "refused":
			t.planned = time.Time{}
			fallthrough
		case "checked":
			if s := t.now(); s != nil {
				s.to = at
			}
		default: // it was let through and then held, so it changed nothing
			if t.now() != nil {
				t.spans = t.spans[:len(t.spans)-1]
			}
			if t.planned.IsZero() && len(t.areas) > 0 {
				t.planned = at
			}
		}
	}
}

// now is the span that has not ended, or nil.
func (t *ticket) now() *span {
	if n := len(t.spans); n > 0 && t.spans[n-1].to.IsZero() {
		return &t.spans[n-1]
	}
	return nil
}

// settle takes over what the package results says about the job, so that both commands say the same.
func (t *ticket) settle(j *results.Job) {
	t.requested = t.requested || len(j.Requests) > 0
	byLabel := t.after && t.last == "refused"
	switch {
	case j.Outcome.Merged():
		t.state = merged
		if t.merged = j.Merged; t.merged.IsZero() {
			t.merged = j.Last
		}
	case j.Outcome == results.Closed && t.last == "solved":
		// Another merge brought what it wanted, so whoever needs it goes on. It changed no file itself.
		t.state, t.merged, t.ended, t.areas = merged, j.Last, j.Last, nil
	case j.Outcome == results.Closed:
		t.state = closed
	case j.Outcome == results.Running && (t.live || !t.requested):
		t.state = running
	case t.requested: // also after a failure: its files are taken until somebody merges or closes the request
		t.state = open
	case j.Outcome == results.Stopped && j.Needs() && !byLabel: // a run that was cut off goes on
		t.state = failed
	}
	if s := t.now(); s != nil {
		switch t.state {
		case merged:
			s.to = t.merged
		case closed, waiting, failed:
			s.to = j.Last
		}
	}
	if t.state != waiting {
		return
	}
	switch {
	case byLabel || t.last == "waiting" && !results.InOrder(t.reason) && strings.Contains(t.reason, "another route"): // a quote can say it too
		t.person = t.reason
	case t.asked:
		t.person = "the plan has to be approved"
	case t.last == "planned" && !t.live:
		t.person = "the project only observes, so the factory does no more than the plan"
	case t.last == "checked" && !t.live:
		t.person = "the change is ready, but opening requests is switched off"
	}
}

// Labels of a person, each with the key of another ticket behind it.
const (
	afterLabel = "after:" // needs it
	sameLabel  = "same:"  // wants the same thing
	freeLabel  = "free:"  // whatever the model says about the two does not count
)

// afterKeys returns the tickets that the after labels name, as the router reads them.
func afterKeys(labels []string) []string { return labelKeys(labels, afterLabel) }

// labelKeys returns the tickets that the labels of one kind name, each one once.
func labelKeys(labels []string, kind string) (keys []string) {
	for _, l := range labels {
		if len(l) < len(kind) || !strings.EqualFold(l[:len(kind)], kind) {
			continue
		}
		key := strings.TrimSpace(l[len(kind):])
		if key != "" && !slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, key) }) {
			keys = append(keys, key)
		}
	}
	return keys
}

// touch says whether two lists of areas hold each other. The scheduler decides it, but a file with code counts
// also when it is a shared one: jobs need not wait for each other there, and still conflict.
func (ts *tickets) touch(a, b []string) bool {
	if yes, _ := scheduler.Overlap(ts.shared, a, b); yes { // read has checked the only thing that can be wrong
		return true
	}
	yes, _ := scheduler.Overlap(nil, slices.DeleteFunc(slices.Clone(a), data), b)
	return yes
}

// data says whether an area is a file that holds data and no code, by its name. In doubt it is code.
func data(area string) bool {
	switch strings.ToLower(path.Ext(area)) {
	case ".json", ".jsonl", ".yaml", ".yml", ".toml", ".txt", ".csv", ".ini", ".xml", ".svg", ".lock", ".mod", ".sum":
		return true
	}
	return false
}

// both names the files because of which two tickets hold each other.
func (ts *tickets) both(a, b *ticket) string {
	var files []string
	for _, x := range a.areas {
		for _, y := range b.areas {
			if !ts.touch([]string{x}, []string{y}) {
				continue
			}
			narrow := x // the narrower one says more
			if strings.HasSuffix(x, "/") || strings.ContainsAny(x, `*?[\`) {
				narrow = y
			}
			_, file, _ := strings.Cut(narrow, ":")
			if !slices.Contains(files, file) {
				files = append(files, file)
			}
		}
	}
	return "both change " + some(files)
}

// some joins names, and only counts those after the third.
func some(names []string) string {
	if n := len(names); n > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), n-3)
	}
	return list(names)
}

func list(names []string) string {
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return strings.Join(names, "")
}
