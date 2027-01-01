// Package results says what became of each ticket: a pure function of the audit log, the settings and
// the time. It asks nobody. The panel and `proofmill results` show what it returns.
//
// It counts the work of the factory. It is no proof that a change is right.
package results

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

// Outcome is the one result that a ticket has.
type Outcome string

const (
	Running   Outcome = "running"
	Waiting   Outcome = "waiting"
	Good      Outcome = "good"
	Unchecked Outcome = "unchecked"
	Broke     Outcome = "broke"
	Reverted  Outcome = "reverted"
	Closed    Outcome = "closed"
	Stopped   Outcome = "stopped"
)

// Outcomes lists all of them, in the order in which they are shown.
var Outcomes = []Outcome{Good, Unchecked, Broke, Reverted, Waiting, Running, Closed, Stopped}

func (o Outcome) Text() string {
	return map[Outcome]string{Running: "still running", Waiting: "waiting for a person", Good: "merged and good", Unchecked: "merged and not checked",
		Broke: "merged and broke something", Reverted: "reverted", Closed: "closed without a merge", Stopped: "stopped"}[o]
}

// Merged says whether the change reached the target branch.
func (o Outcome) Merged() bool { return o == Good || o == Unchecked || o == Broke || o == Reverted }

// The way in which a ticket got its request.
const (
	First     = "first"     // nothing had to be tried again
	Repaired  = "repaired"  // the writer repaired its change after a failed check
	Recovered = "recovered" // Auto-recover tried a step again, such as after a busy server
	Restarted = "restarted" // the job had stopped, and a later run finished it
	Red       = "red"       // the request is there, but its checks stayed red
)

// The stations of a job, with the names that the panel uses.
const (
	atStart    = "Start"
	atPlan     = "Plan"
	atApproval = "Approval"
	atBuild    = "Build"
	atChecks   = "Checks"
	atRequest  = "Request"
	atMerge    = "Merge"
)

// station is the name of a step of the router, or "" for one that has no station.
func station(step string) string {
	for _, s := range []string{atStart, atPlan, atApproval, atBuild, atChecks, atRequest} {
		if strings.EqualFold(s, step) {
			return s
		}
	}
	return ""
}

// Check is what the factory saw on the target branch after the merge, for one repo.
type Check struct {
	Repo   string    `json:"repo"`
	State  string    `json:"state"` // healthy, broken, unclear, unchecked
	Reason string    `json:"reason,omitempty"`
	Link   string    `json:"link,omitempty"`
	Log    string    `json:"log,omitempty"`    // the end of it
	Before string    `json:"before,omitempty"` // the checks of the commit before the merge
	At     time.Time `json:"at,omitzero"`
}

// Job is one ticket with its result.
type Job struct {
	Key      string   `json:"job"`
	Project  string   `json:"project"`
	Outcome  Outcome  `json:"result"`
	Note     string   `json:"note,omitempty"`      // what is known besides the result
	Step     string   `json:"step,omitempty"`      // where it waits or stopped
	Cause    *Cause   `json:"cause,omitempty"`     // only when it stopped
	Reason   string   `json:"reason,omitempty"`    // the words of the log
	LastStep string   `json:"last_step,omitempty"` // of the last writer that failed in this run and was tried again: text of a model
	Resumed  string   `json:"resumed,omitempty"`   // the step where this run went on after an earlier one was killed
	Next     string   `json:"next,omitempty"`      // the next step of a person, when one is needed
	Link     string   `json:"link,omitempty"`      // where that step is done, when it is not the page of the job
	Requests []string `json:"requests,omitempty"`
	How      string   `json:"how,omitempty"` // first, repaired, recovered, restarted or red, once there is a request
	After    []Check  `json:"after,omitempty"`
	Revert   string   `json:"revert,omitempty"`  // the address of an open draft that takes the change back
	Healing  bool     `json:"healing,omitempty"` // it broke the target branch, and the factory repairs that now
	Repair   string   `json:"repair,omitempty"`  // the address of the ticket for it
	Sample   *Sample  `json:"sample,omitempty"`  // only when it was picked for a look after the merge

	// Remaining is what the plan left of the ticket. It is there once every request is merged.
	Remaining string `json:"remaining,omitempty"`

	// ByClass are the open requests that wait because of the class of their change, with the place that gave it.
	ByClass []ByClass `json:"by_class,omitempty"`

	// Conflicts are those of open requests that wait until a person starts the job again; see config.Route.WaitsWithConflicts.
	Conflicts []Conflict `json:"conflicts,omitempty"`

	Began     time.Time `json:"began,omitzero"`
	Last      time.Time `json:"last,omitzero"`
	Requested time.Time `json:"requested,omitzero"`
	Merged    time.Time `json:"merged,omitzero"`

	USD       float64 `json:"usd"`
	Estimated bool    `json:"estimated,omitempty"` // a part of it is an estimate that nobody bills
	Highest   bool    `json:"highest,omitempty"`   // a part of it is the highest possible price, because the real one is not known

	// While the log is read.
	state, reason string // of the last run
	at            string
	ended         bool
	repos         []string // of the plan
	left          string   // what the plan leaves of the ticket
	hands         bool     // a person closed, moved or changed the ticket, so the factory leaves it alone
	class         string   // the risk class of the plan
	setup         string   // the hash of the setup that made the first request, or that would make it; empty when the log does not say it
	opened        bool     // the first request was opened, also when a kill hid the end of that run
	title         string   // of the ticket, when the log has it: text of others
	seen          map[string]followed
	outcomes      map[string]bool   // of older logs, by request: merged or not
	merges        time.Time         // the last one that an older log knows
	merging       map[string]string // by request: the commit that the factory last tried to merge, unless the forge refused it
	ours          map[string]bool   // by request: the factory merged it
	looked        map[string]bool   // by repo: the target branch was healthy or broken after the merge
	reported      bool              // somebody said that the change was taken back
	drafts        []string
	ready         bool // the request was handed over at least once
	repaired      bool
	recovered     bool
	restarted     bool
	red           bool
	atOnce        bool                 // the request was opened to merge without a person and without trust
	locked        string               // it does not, because a merge went wrong, and this says until when
	held          string               // the last reason why it did not merge yet
	guess         float64              // the part of USD that is an estimate
	lost          float64              // booked for the last worker, which did not say what it used
	kept          map[string]bool      // the requests whose conflict the factory leaves to a person
	noted         map[string]*Conflict // by request: the conflict that the factory noted and did not solve
	tried         string               // the cause of the last new try of this run
	gone          string               // why nobody wants the ticket any more
	mend          string               // the last step to repair the target branch: rerun, ticket or kept
	mended        time.Time
	unmended      string // why a person has to do it
	label         bool   // an after label gave the last answer
	spends        []spend
	gates         []verdict // what the gates of the last run said about its requests, in their order
	gated         bool      // these gates are of the run that is under way
	asking        verdict   // the request that the next answer is about, when the log has a record of it
}

// ByClass is an open request that a person has to merge because of its class.
type ByClass struct {
	Request string `json:"request,omitempty"` // empty when the log does not say which one it is
	Reason  string `json:"reason"`            // with the file and the line
}

// Conflict is a merge conflict that the factory leaves until a person decides about the request.
type Conflict struct {
	Request string   `json:"request"`
	Repo    string   `json:"repo"`
	Head    string   `json:"head"` // the commit of the request
	Base    string   `json:"base"` // the commit of the target branch
	Files   []string `json:"files,omitempty"`

	asked bool // a person wants it solved now
}

// WithConflict says where a request with such a conflict is.
const WithConflict = "waits for you, with a merge conflict"

// verdict is one answer of the gates about a request. Without a record of the request, repo and id are empty.
type verdict struct {
	repo, id, reason string
	second           bool // a second review may decide about it
}

// spend is one usage record of a job with its own time.
type spend struct {
	audit.Spend
	at time.Time
}

type followed struct {
	Repo     string    `json:"repo"`
	URL      string    `json:"url"`
	State    string    `json:"state"`
	CI       string    `json:"ci"`
	Conflict bool      `json:"conflict"`
	MergedAt time.Time `json:"merged_at"`
	Reverts  bool      `json:"reverts"`
}

// Watched is how long the factory looks at the checks of a merged commit.
const Watched = 7 * 24 * time.Hour

// SecondReview stands before the name of a job in the records about the money of its second review. That review comes
// after the job, so a limit that ends it is not the end of the job.
const SecondReview = "second:"

// Spender returns the job that a record of money belongs to.
func Spender(r audit.Record) string {
	if r.Action == "usage" {
		return strings.TrimPrefix(r.Job, SecondReview)
	}
	return r.Job
}

// Of returns every ticket of the log, the newest first. Records and fields that it does not know are
// left out, because an older or a newer version may have written them.
func Of(recs []audit.Record, c *config.Config, now time.Time) []*Job {
	jobs := map[string]*Job{}
	var out []*Job
	for _, r := range recs {
		r.Job = Spender(r)
		j := jobs[r.Job]
		if j == nil {
			begins := r.Action == "gate.start" || r.Action == "plan" || r.Action == "approval.wanted" || strings.HasPrefix(r.Action, "job.")
			spends := r.Action == "usage" || r.Action == "limit" || r.Action == "recover" // can come before the first gate
			if r.Job == "" || strings.Contains(r.Job, ":") || !begins && !spends {        // such as the replay of a lesson
				continue
			}
			j = &Job{Key: r.Job, state: "running", at: atStart, seen: map[string]followed{}, outcomes: map[string]bool{}, kept: map[string]bool{}, noted: map[string]*Conflict{},
				merging: map[string]string{}, ours: map[string]bool{}, looked: map[string]bool{}}
			jobs[r.Job] = j
			out = append(out, j)
		}
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		if j.Began.IsZero() {
			j.Began = at
		}
		if j.take(r, at) {
			j.Last = at
		}
	}
	for _, j := range out {
		j.Project = project(c, j)
		j.settle(c, now)
	}
	slices.SortStableFunc(out, func(a, b *Job) int { return b.Last.Compare(a.Last) })
	return out
}

// take reads one record. It returns whether the record is news about the job.
func (j *Job) take(r audit.Record, at time.Time) bool {
	read := func(to any) { json.Unmarshal(r.Detail, to) } // what does not fit stays empty
	var d struct {
		Allow, Wait bool
		Reason      string
		Setup       string
	}
	if r.Action == "gate.start" || r.Action == "publish.resume" || strings.HasPrefix(r.Action, "job.") {
		j.gated, j.asking = false, verdict{} // the next answer is the first one of another run
	}
	switch r.Action {
	case "gate.start":
		read(&d)
		if d.Allow && !j.opened && !j.ready && len(j.Requests) == 0 {
			j.setup = d.Setup // a later run repairs the request, and did not make it
		}
		if !j.ended && j.ran() || j.ended && (j.state == "refused" || j.state == "failed") {
			j.restarted = j.restarted || !j.ready
		}
		j.state, j.reason, j.ended, j.lost, j.tried, j.gone, j.LastStep, j.Resumed, j.at = "running", "", false, 0, "", "", "", "", atStart
		if d.Allow {
			j.at = atPlan
		}
	case "resume":
		var s struct{ Step string }
		read(&s)
		j.Resumed = station(s.Step)
	case "publish.resume":
		j.at = atRequest
	case "plan":
		var p struct {
			Plan   contract.Plan `json:"plan"`
			Ticket struct {
				Title string `json:"title"`
			} `json:"ticket"`
		}
		read(&p)
		j.title = cmp.Or(p.Ticket.Title, j.title)
		j.repos, j.class, j.left = nil, p.Plan.RiskClass, p.Plan.Remaining
		for _, c := range p.Plan.Changes {
			j.repos = append(j.repos, c.Repo)
		}
		j.at = atApproval
	case "gate.plan":
		if read(&d); d.Allow {
			j.at = atBuild
		} else {
			j.at = atApproval
		}
	case "approval.wanted":
		j.at, j.state, j.reason = atApproval, "waiting", "waiting for a person to approve the plan"
	case "approval.answer":
		var a struct {
			Approve bool
			By      string
		}
		read(&a)
		j.at, j.ended = atApproval, true
		if j.state = "approved"; !a.Approve {
			j.state, j.reason = "refused", "the plan was rejected by "+a.By
		}
	case "round":
		var n struct {
			Refused  string
			Evidence []json.RawMessage
		}
		read(&n)
		switch {
		case n.Refused == "":
			j.at = atRequest
		case len(n.Evidence) == 0:
			j.at, j.repaired = atBuild, true // if it gets a request at all
		default:
			j.at, j.repaired = atChecks, true
		}
	case "recover":
		var t struct {
			Step, Repo, Cause string
			LastStep          string `json:"last_step"`
		}
		read(&t)
		j.LastStep = cmp.Or(t.LastStep, j.LastStep)
		if t.Repo == "" {
			j.recovered, j.tried = true, t.Cause
			j.at = cmp.Or(station(t.Step), j.at)
		} else { // the writer goes on with the log of the failure
			j.repaired, j.at = true, atBuild
		}
	case "replan":
		var n struct{ Outdated bool }
		read(&n)
		j.repaired, j.at = j.repaired || !n.Outdated, atPlan // nothing was wrong with a plan that is only too old
	case "ticket.kept":
		j.hands = true
		return false
	case "ticket.gone":
		read(&d)
		j.gone = d.Reason
	case "conflict.found", "conflict.kept":
		var n struct{ URL string }
		read(&n)
		j.kept[n.URL] = r.Action == "conflict.kept"
		delete(j.noted, n.URL)
		return false // it says nothing about where the job is
	case "conflict.solved":
		var n struct{ URL string }
		read(&n)
		delete(j.noted, n.URL)
		return false
	case "conflict.waits", "conflict.asked":
		var n struct {
			Repo, URL, Head, Base string
			Files                 []string
		}
		read(&n)
		if r.Action == "conflict.waits" {
			j.noted[n.URL] = &Conflict{Request: n.URL, Repo: n.Repo, Head: n.Head, Base: n.Base, Files: n.Files}
			return false
		}
		was := j.noted[n.URL]
		if was == nil || was.Head != n.Head || was.Base != n.Base {
			return false
		}
		was.asked = true
	case "ci":
		var n struct{ CI string }
		read(&n)
		if j.red = n.CI == "failed"; j.red {
			j.at, j.repaired = atChecks, true
		} else {
			j.at = atRequest
		}
	case "gate.merge":
		read(&d)
		if !j.gated {
			j.gates, j.gated = nil, true
		}
		j.asking.reason = d.Reason
		j.gates, j.asking = append(j.gates, j.asking), verdict{}
		j.at = atMerge
	case "usage":
		var s audit.Spend
		read(&s)
		j.spends = append(j.spends, spend{s, at})
		u := s.Usage
		if u.USD > 0 {
			j.USD += u.USD
			if u.Estimated {
				j.Estimated, j.guess = true, j.guess+u.USD
			}
			j.Highest = j.Highest || !u.Measured && !u.Estimated
		}
		if j.lost = 0; !u.Measured && !u.Estimated && u.InputTokens == 0 && u.OutputTokens == 0 {
			j.lost = u.USD
		}
		if at := map[string]string{"planner": atPlan, "writer": atBuild, "reviewer": atChecks}[s.Role]; at != "" && !j.ended {
			j.at = at
		}
	case "limit":
		read(&d)
		j.reason = d.Reason
	case "request.state":
		var f followed
		read(&f)
		j.seen[f.URL] = f
		return f.State != "open"
	case "autonomy.opened":
		var o struct {
			Level, Repo, ID string
			Second          json.RawMessage
		}
		read(&o)
		second := len(o.Second) > 0 // then a no of that review is what leaves it to a person, and not the class alone
		j.opened, j.asking = true, verdict{repo: o.Repo, id: o.ID, second: second}
		j.atOnce, j.locked, j.held = o.Level == "auto_now" || second, "", ""
		return false // the request itself is in another record
	case "autonomy.held":
		var h struct{ Why string }
		read(&h)
		if j.locked, j.held = "", h.Why; strings.HasPrefix(h.Why, "merging without a person is off for this project") {
			j.locked = h.Why
		}
		return false
	case "autonomy.merging", "autonomy.merge_failed":
		var m struct{ Repo, ID, Head string }
		read(&m)
		if r.Action == "autonomy.merge_failed" {
			m.Head = ""
		}
		j.merging[m.Repo+" "+m.ID] = m.Head
		return false // only the outcome is news
	case "autonomy.outcome":
		var o struct {
			Repo, ID, Head string
			Merged         bool
		}
		read(&o)
		name := o.Repo + " " + o.ID
		j.outcomes[name] = o.Merged
		j.ours[name] = o.Merged && o.Head != "" && o.Head == j.merging[name]
		if o.Merged {
			j.merges = at
		}
	case "autonomy.revert": // also written with a draft, so only without one a person said it
		var o struct{ Practised bool }
		read(&o)
		j.reported = j.reported || !o.Practised
	case "sample.picked":
		if j.Sample == nil {
			j.Sample = &Sample{}
		}
		return false // a look afterwards is no news about the work, like the next one
	case "sample.judged":
		var a struct{ Answer, Kind string }
		read(&a)
		j.judge(a.Answer, a.Kind)
		return false
	case "revert":
		var o struct{ Reverts []struct{ URL string } }
		read(&o)
		for _, x := range o.Reverts {
			if x.URL != "" && !slices.Contains(j.drafts, x.URL) {
				j.drafts = append(j.drafts, x.URL)
			}
		}
	default:
		if state, ok := strings.CutPrefix(r.Action, "main."); ok {
			var m struct{ URL, Reason string }
			read(&m)
			j.mend, j.mended, j.Repair, j.unmended = state, at, m.URL, m.Reason
			return false // it says nothing about the job itself
		}
		if state, ok := strings.CutPrefix(r.Action, "after."); ok {
			j.check(r, state, at)
			return true
		}
		state, ok := strings.CutPrefix(r.Action, "job.")
		if !ok {
			return false
		}
		j.end(r, state, at)
	}
	return true
}

// ran reports whether the run that is under way did more than begin.
func (j *Job) ran() bool { return j.at != atStart && j.state == "running" }

func (j *Job) check(r audit.Record, state string, at time.Time) {
	var d struct {
		Repo, Reason, Log, Before string
		Link                      string
		Signals                   []struct {
			Kind, Detail string
			OK           bool
		}
	}
	json.Unmarshal(r.Detail, &d)
	if state == "healthy" || state == "broken" {
		j.looked[d.Repo] = true
	}
	c := Check{Repo: d.Repo, State: state, Reason: d.Reason, Link: d.Link, Log: d.Log, Before: d.Before, At: at}
	for _, s := range d.Signals { // the record of a watch with targets has no reason of its own
		if !s.OK && c.Reason == "" && state != "healthy" {
			c.Reason = s.Kind + ": " + s.Detail
		}
	}
	if i := slices.IndexFunc(j.After, func(o Check) bool { return o.Repo == c.Repo }); i >= 0 {
		j.After[i] = c
		return
	}
	j.After = append(j.After, c)
}

func (j *Job) end(r audit.Record, state string, at time.Time) {
	var d struct {
		Result struct {
			Requests []string
			Reason   string
		}
		After bool // the answer comes from an after label
	}
	json.Unmarshal(r.Detail, &d)
	j.state, j.ended = state, true
	if state == "waiting" && InOrder(d.Result.Reason) { // its plan is approved, also when an earlier run said so
		j.at = atBuild
	}
	if j.label = d.After; j.label { // it did not begin, even when an earlier run had a plan
		j.at = atStart
	}
	if d.Result.Reason != "" || state != "failed" { // a limit is known already
		j.reason = d.Result.Reason
	}
	if len(d.Result.Requests) > 0 {
		j.Requests = d.Result.Requests
	}
	if (state == "opened" || state == "exists") && !j.ready {
		j.ready, j.at = true, atMerge
		j.Requested = at
	}
}

// settle gives the job its one result.
func (j *Job) settle(c *config.Config, now time.Time) {
	forge := j.forge()
	if len(j.Requests) > 0 || j.ready || forge != "" {
		switch {
		case j.restarted:
			j.How = Restarted
		case !j.ready && j.red:
			j.How = Red
		case j.repaired:
			j.How = Repaired
		case j.recovered:
			j.How = Recovered
		default:
			j.How = First
		}
	}
	live := !j.ended && j.state == "running"
	switch quiet := now.Sub(j.Last); {
	case forge != "" && !(live && j.ran() && quiet < silence(c)): // what the forge says is the end of the story
		j.Reason = ""
		j.landed(c, forge, now)
	case live && quiet >= silence(c):
		j.Outcome, j.Step, j.Cause = Stopped, j.at, causes["cut off"]
	case live:
		j.Outcome, j.Step = Running, j.at
	case j.state == "solved":
		j.Outcome, j.Note = Closed, cmp.Or(j.reason, "another merge solved it already")
	case (j.state == "refused" || j.state == "failed") && len(j.Requests) == 0 && (j.gone != "" || Withdrawn(j.reason)):
		j.Outcome, j.Note = Closed, cmp.Or(j.gone, "somebody closed the ticket or took its label while the factory worked on it")
	case (j.state == "refused" || j.state == "failed") && !Elsewhere(j.reason):
		j.Outcome, j.Step, j.Reason = Stopped, j.at, j.reason
		if j.Cause = j.why(); j.label {
			j.Cause = wrongLabel
		} else if c := ofReservation(j.reason); c != nil {
			j.Cause = c
		}
		if !j.goesOn() {
			j.Next = j.Cause.Next
		}
	case j.state == "waiting" && Drained(j.reason): // nobody has to do anything for it
		j.Outcome, j.Step, j.Reason, j.Cause = Stopped, j.at, j.reason, causes["ended"]
	default:
		j.Outcome, j.Step, j.Reason = Waiting, j.at, j.reason
		j.waits(c, now)
	}
}

// wrongLabel is the cause of a job that an after label refused.
var wrongLabel = &Cause{Person, "an after label of the ticket cannot work", "Read the reason, and correct or take away the label. The next run asks again."}

// taken fits the reason of a run that ended because its ticket was closed, moved or lost its label.
var taken = regexp.MustCompile(`^(stopped: )?issue (left the active states|reached terminal state)\b`)

// Withdrawn reports whether a run ended because nobody wants its ticket any more.
func Withdrawn(reason string) bool { return taken.MatchString(reason) }

// soon fits the reasons for which a request does not merge yet that end without a person.
var soon = regexp.MustCompile(`^(a check may still appear|nobody knows yet whether|the CI is not finished|the CI of the main branch has not finished)| until the checks of the main branch pass again`)

// Drained reports whether a job ended with this reason because somebody drained the run, see control.Drain.
func Drained(reason string) bool { return drained.MatchString(reason) }

var drained = regexp.MustCompile(`the run ends soon, because .* asked for it at .*, and the next run goes on with this job`)

// silence is how long a job may say nothing while it works. The longest step is one worker or one check.
func silence(c *config.Config) time.Duration {
	return max(6*time.Hour, 2*time.Duration(max(c.Limit("worker_minutes"), c.Limit("check_minutes")))*time.Minute)
}

// forge sums up what the forge said: "reverted", "closed", "merged" or "" when it is still open.
func (j *Job) forge() string {
	merged, known := 0, false
	for _, u := range j.Requests {
		f, ok := j.seen[u]
		known = known || ok
		switch f.State {
		case "closed":
			return "closed"
		case "merged":
			merged++
			if f.MergedAt.After(j.Merged) {
				j.Merged = f.MergedAt
			}
		}
	}
	all := known && merged == len(j.Requests)
	if !known { // a log from before the factory followed its requests
		for _, ok := range j.outcomes {
			if !ok {
				return "closed"
			}
			merged++
		}
		all, j.Merged = merged > 0 && merged >= len(j.Requests), j.merges
	}
	back := j.reported && len(j.drafts) == 0
	for _, f := range j.seen {
		back = back || f.Reverts && f.State == "merged"
	}
	for _, u := range j.drafts {
		if s := j.seen[u].State; s == "" || s == "open" {
			j.Revert = u
		}
	}
	switch {
	case back:
		return "reverted"
	case all:
		return "merged"
	}
	j.Merged = time.Time{}
	return ""
}

// alone reports whether the factory merged every request of the job. What the log does not show was
// done by a person.
func (j *Job) alone() bool {
	if len(j.Requests) == 0 { // an older log may not name them
		for name := range j.outcomes {
			if !j.ours[name] {
				return false
			}
		}
		return len(j.outcomes) > 0
	}
	return !slices.ContainsFunc(j.Requests, func(u string) bool { return !j.merged(u) })
}

// merged reports whether the factory merged the request with this address.
func (j *Job) merged(address string) bool {
	for name, ours := range j.ours {
		if repo, id, _ := strings.Cut(name, " "); ours && j.is(address, repo, id) {
			return true
		}
	}
	return false
}

// is reports whether the request with this address is the one with this number in repo.
func (j *Job) is(address, repo, id string) bool {
	if repo == "" || id != path.Base(address) {
		return false
	}
	if f, ok := j.seen[address]; ok {
		return strings.EqualFold(f.Repo, repo)
	}
	return strings.Contains(strings.ToLower(address), "/"+strings.ToLower(repo)+"/")
}

// placed fits the reason of a request that waits because of its class, when it names the place.
var placed = regexp.MustCompile(`^class "[^"]*" always needs a person: .`)

// byClass returns the open requests that wait because of their class. Without a place, as in older logs, a
// request is not among them.
func (j *Job) byClass() (out []ByClass) {
	for i, g := range j.gates {
		if g.second || !placed.MatchString(g.reason) {
			continue
		}
		address := ""
		if at := slices.IndexFunc(j.Requests, func(u string) bool { return j.is(u, g.repo, g.id) }); at >= 0 {
			address = j.Requests[at]
		} else if g.repo == "" && len(j.gates) == len(j.Requests) { // the gates answer in the order of the requests
			address = j.Requests[i]
		}
		if s := j.seen[address].State; s == "merged" || s == "closed" {
			continue
		}
		out = append(out, ByClass{Plain(address), Plain(g.reason)})
	}
	return out
}

// checked reports whether the target branch was healthy or broken after the merge of every request.
func (j *Job) checked() bool { return len(j.looked) > 0 && len(j.looked) >= len(j.Requests) }

// mergedFor reports whether the last merge of the job is known to be at least so long ago.
func (j *Job) mergedFor(age time.Duration, now time.Time) bool {
	for _, u := range j.Requests {
		if f := j.seen[u]; f.State == "merged" && f.MergedAt.IsZero() {
			return false
		}
	}
	return !j.Merged.IsZero() && now.Sub(j.Merged) >= age
}

// landed is for a job whose requests are all merged or closed.
func (j *Job) landed(c *config.Config, forge string, now time.Time) {
	switch forge {
	case "reverted":
		j.Outcome = Reverted
		return
	case "closed":
		j.Outcome = Closed
		return
	}
	if !j.hands {
		j.Remaining = j.left
	}
	good := 0
	for _, a := range j.After {
		switch a.State {
		case "broken":
			j.Outcome, j.Step, j.Reason, j.Link = Broke, atMerge, a.Reason, a.Link
			j.Next = "Look at the failed checks. Then repair the target branch, or draft a revert on the page of the job."
			switch {
			case j.Revert != "":
				j.Next, j.Link = "Read the draft that takes the change back, and merge or close it.", j.Revert
			case j.mend == "rerun" && now.Sub(j.mended) < 24*time.Hour:
				j.Healing, j.Next, j.Note = true, "", "the factory runs the failed checks once more, and nobody has to do anything now"
			case j.mend == "ticket" && now.Sub(j.mended) < Watched:
				j.Healing, j.Next, j.Link, j.Note = true, "", j.Repair, "the factory repairs the target branch with a ticket of its own, and nobody has to do anything now"
			case j.mend == "kept":
				j.Reason += ". The factory did not repair it: " + j.unmended
			}
			return
		case "healthy":
			good++
		default:
			j.Note = a.Reason
		}
	}
	if good > 0 && good >= len(j.Requests) {
		j.Outcome = Good
		return
	}
	j.Outcome = Unchecked
	switch {
	case j.Note != "":
	case !c.Feature("after_merge").On:
		j.Note = "the check after a merge is switched off"
	case j.Merged.IsZero() || now.Sub(j.Merged) < Watched:
		j.Note = "the factory still waits for the checks of the target branch"
	default:
		j.Note = "nobody looked at the target branch after this merge"
	}
}

// address finds the request in the reason of a job that waits for it.
var address = regexp.MustCompile(`https?://\S+`)

// noRequest is the next step of a job that did all it may: its change passed every check. compare knows it by this text.
const noRequest = "The change passed its checks, but opening requests is switched off."

// ordered and stuck end the reasons of a job that waits for its turn, as the router writes them. The second one
// says that only a person can end the wait.
const (
	ordered = "(orchestrate)"
	stuck   = ", so a person has to look " + ordered
)

// InOrder reports whether a job with this reason waits for its turn among the tickets, and ByPerson whether
// only a person can end that.
func InOrder(reason string) bool  { return strings.HasSuffix(reason, ordered) }
func ByPerson(reason string) bool { return strings.HasSuffix(reason, stuck) }

// elsewhere are the two reasons of a job whose ticket another factory has, as the package reserve writes them: it
// had the ticket first, or it took it over. Both come only from a commit of that factory.
var elsewhere = regexp.MustCompile(`^another factory has this ticket\..*\(reserve_tickets\)$|(^|: )the reservation is lost, because another factory has taken the ticket over .*\(reserve_tickets\)`)

// Elsewhere reports whether a job ended with this reason because another factory has its ticket.
func Elsewhere(reason string) bool {
	return elsewhere.MatchString(reason) && ofReservation(reason) == nil
}

const unreserved = "the server does not accept the reservation of the ticket: "

var (
	notReserved = &Cause{Trouble, "the forge does not accept the reservation of the ticket", "Read the reason. Let the account of the factory push to refs/proofmill/tickets/ in the first repo of the project, or switch reserve_tickets off." + again}
	leftBehind  = &Cause{Person, "another factory had the ticket before and left work behind", "Look at the request or the branch that the reason names. Merge the request, or close it and remove the branch." + again}
)

// ofReservation is the cause of a job that stopped because of the reservation of its ticket, or nil. The rest of
// the reason can be the words of a server, so only its beginning counts.
func ofReservation(reason string) *Cause {
	switch {
	case strings.HasPrefix(reason, unreserved):
		return notReserved
	case strings.HasPrefix(reason, "another factory worked on this ticket before and left "):
		return leftBehind
	}
	return nil
}

// waits says what a person has to do.
func (j *Job) waits(c *config.Config, now time.Time) {
	switch j.state {
	case "approved":
		j.Next = "The plan is approved. Start a run, which goes on with it."
	case "planned":
		j.Next = "Read the plan. The project is set to observe, so the factory does no more."
	case "checked":
		j.Next = noRequest
	case "opened", "exists":
		j.at, j.Step = atMerge, atMerge
		j.Next = "Read the request, and merge or close it."
		hand := "" // what the factory does about it by itself
		j.ByClass = j.byClass()
		if len(j.ByClass) > 0 { // then a person merges all requests of the job, see autonomy.Open
			j.Next = "Read the request, and merge or close it, because " + j.ByClass[0].Reason + "."
		} else if j.atOnce && slices.ContainsFunc(c.Routes, func(r config.Route) bool { return Name(r) == j.Project && r.MayMerge() == 2 }) {
			j.Next = "The factory merges it when everything passes. The page of the job says what speaks against that."
			if j.held == "" || soon.MatchString(j.held) {
				hand = "the factory merges it when everything passes, and nobody has to do anything now"
			}
			switch {
			case strings.HasPrefix(j.held, "the second review "):
				j.Next = "The second review did not say yes. Read its answers on the page of the job, then merge or close the request."
			case strings.HasPrefix(j.held, "a person decides about class "):
				j.Next = "Read the request, and merge or close it."
			case strings.Contains(j.locked, " until the checks of the main branch pass again"):
				j.Next = "Merging without a person is off since a merge broke the main branch. The factory goes on when its checks pass again."
			case j.locked != "":
				j.Next = "Merging without a person is off since a merge went wrong. An admin turns it on again on the page Automation, and then the factory merges this."
			}
		}
		if len(j.Requests) == 0 {
			return
		}
		solves := slices.ContainsFunc(c.Routes, func(r config.Route) bool { return Name(r) == j.Project && r.WaitsWithConflicts() })
		j.Link = j.Requests[0]
		for _, u := range j.Requests { // the first one that is still open
			f := j.seen[u]
			if f.State == "merged" {
				continue
			}
			j.Link = u
			if f.Conflict || f.CI == "failed" {
				hand = ""
			}
			switch {
			case f.Conflict && !j.kept[u] && j.noted[u] != nil && j.noted[u].asked && solves:
				j.Next = "A person asked the factory to solve the conflict with the target branch. It does so in its next round, so wait for that."
				hand = "the factory solves the conflict with the target branch in its next round, because a person asked for it, and nobody has to do anything now"
			case f.Conflict && !j.kept[u] && slices.ContainsFunc(c.Routes, func(r config.Route) bool { return Name(r) == j.Project && r.Conflicts() }):
				j.Next = "The request has a conflict with the target branch. The factory tries to solve it in its next round, so wait for that."
				hand = "the factory solves the conflict with the target branch in its next round, and nobody has to do anything now"
			case f.Conflict:
				j.Next = "The request has a conflict with the target branch. Solve it, or close the request."
			case f.CI == "failed":
				j.Next = "The checks of the request fail. Read why, then repair or close it."
			}
			break
		}
		if j.Conflicts = nil; solves {
			j.Conflicts = j.undecided()
		}
		if len(j.Conflicts) > 0 {
			w := j.Conflicts[0]
			j.Link, hand = w.Request, ""
			j.Next = "The request " + WithConflict
			if len(w.Files) > 0 {
				j.Next += " in " + Plain(strings.Join(w.Files, ", "))
			}
			j.Next += ". To get it solved, start the job again on its page or with proofmill again " + Plain(j.Key) + ". All checks run again, and then you merge the request. Or close it."
		}
		if hand != "" && now.Sub(j.Last) < 24*time.Hour { // after a day of silence somebody should look
			j.Outcome, j.Next, j.Note = Running, "", hand
		}
	default:
		switch {
		case Elsewhere(j.reason):
			j.Note = "another factory has this ticket, and nobody has to do anything here"
		case ByPerson(j.reason):
			j.Next = "Read the reason. Then see to the ticket that it names, or take away the after: label."
		case InOrder(j.reason):
			j.Note = "it starts by itself when the order of the tickets lets it, and nobody has to do anything now"
		case strings.Contains(j.reason, "limit open_requests"):
			j.Next = "Merge or close some open requests. Then start a run."
		case strings.Contains(j.reason, "(hold_overlap)"):
			j.Next = "Merge or close the request that the reason names. A later run then starts the job."
			j.Link = address.FindString(j.reason)
		case strings.Contains(j.reason, "another route"):
			j.Next = "Take away one label, so that only one project takes this ticket."
		case strings.HasPrefix(j.reason, "waits for "):
			j.Next = "Merge the request of " + strings.TrimPrefix(j.reason, "waits for ") + ", or close the ticket. The next run after that starts this one. To start it now, take away its after label."
		default:
			j.Next = "Read the plan, and approve or reject it."
		}
	}
}

// undecided returns the noted conflicts of open requests that no person has decided about yet.
func (j *Job) undecided() (out []Conflict) {
	for _, u := range j.Requests {
		if f, w := j.seen[u], j.noted[u]; w != nil && !w.asked && f.State == "open" && f.Conflict {
			out = append(out, *w)
		}
	}
	return out
}

// Needs says whether a person has to do something for this job.
func (j *Job) Needs() bool {
	return j.Outcome == Waiting && !Elsewhere(j.reason) && (!InOrder(j.reason) || ByPerson(j.reason)) || j.Outcome == Stopped && !j.goesOn() || j.Outcome == Broke && !j.Healing
}

// goesOn says that only the end of the run stopped the job, so the next one goes on with its ticket.
func (j *Job) goesOn() bool { return j.Cause == causes["ended"] || j.Cause == causes["cut off"] }

// Need returns the jobs that need a person, what is broken first and then the newest. A job that has
// been quiet for longer than age is left out.
func Need(jobs []*Job, now time.Time, age time.Duration) []*Job {
	out := slices.DeleteFunc(slices.Clone(jobs), func(j *Job) bool { return !j.Needs() || now.Sub(j.Last) > age })
	slices.SortStableFunc(out, func(a, b *Job) int {
		rank := func(j *Job) int { return slices.Index([]Outcome{Broke, Waiting, Stopped}, j.Outcome) }
		return cmp.Compare(rank(a), rank(b))
	})
	return out
}

// Parts returns the merged jobs that left a part of their ticket, in the order of jobs. One that has been quiet
// for longer than age is left out.
func Parts(jobs []*Job, now time.Time, age time.Duration) []*Job {
	return slices.DeleteFunc(slices.Clone(jobs), func(j *Job) bool { return j.Remaining == "" || now.Sub(j.Last) > age })
}

// Name is what people call a project.
func Name(r config.Route) string {
	if r.Name != "" {
		return r.Name
	}
	return fmt.Sprintf("%s to %s", r.From.Connection, strings.Join(r.To.Repos, ", "))
}

// Unknown is the project of a job that fits no route of the settings of today.
const Unknown = "unknown project"

var notKey = regexp.MustCompile(`[^A-Za-z0-9]+`)

// project finds the route of a job: by the repos that it changes, and without a plan by its name, which
// begins with the place of the tickets. When several fit equally well, nobody can tell.
func project(c *config.Config, j *Job) string {
	best, names := 0, []string(nil)
	for _, r := range c.Routes {
		points := 0
		if len(j.repos) > 0 && !slices.ContainsFunc(j.repos, func(repo string) bool { return !slices.Contains(r.To.Repos, repo) }) {
			points = 2
		} else if len(j.repos) > 0 {
			continue
		}
		place := strings.Trim(notKey.ReplaceAllString(c.Tracker(r).Path, "-"), "-")
		if i := strings.LastIndex(j.Key, "-"); i > 0 && place != "" && strings.EqualFold(j.Key[:i], place) {
			points++
		}
		if name := Name(r); points > best {
			best, names = points, []string{name}
		} else if points == best && points > 0 && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 && len(c.Routes) == 1 && len(j.repos) == 0 {
		return Name(c.Routes[0])
	}
	if len(names) != 1 {
		return Unknown
	}
	return names[0]
}

var amounts = regexp.MustCompile(`this run used ([0-9.]+) of ([0-9.]+) US dollars \(usd_per_run\)`)

// only reports whether a limit of the job was reached just because the last worker did not say what it
// used, so that the most it could have used was booked.
func (j *Job) only() bool {
	m := amounts.FindStringSubmatch(j.reason)
	if m == nil || j.lost <= 0 {
		return false
	}
	used, _ := strconv.ParseFloat(m[1], 64)
	limit, _ := strconv.ParseFloat(m[2], 64)
	return used-j.lost <= limit
}
