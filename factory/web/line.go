package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
)

// The stations that every job passes, in order.
const (
	atStart = iota
	atPlan
	atApproval
	atBuild
	atChecks
	atRequest
	atMerge
)

var stations = [...]string{"Start", "Plan", "Approval", "Build", "Checks", "Request", "Merge"}

// mark is what is known about a job at one station. The states are passed, failed, now, waiting,
// person (the factory is done, a person goes on) and, when nothing happened there, "".
type mark struct{ State, Note string }

func (m mark) Text() string {
	if s, ok := map[string]string{"": "not reached", "now": "in progress", "person": "for a person"}[m.State]; ok {
		return s
	}
	return m.State
}

// round is one attempt of the writer in one repo, or one answer of the forge's CI.
type round struct {
	Repo     string              `json:"repo"`
	Round    int                 `json:"round"`
	Files    []string            `json:"files"`
	Evidence []contract.Evidence `json:"evidence"`
	Refused  string              `json:"refused"`
	CI       string              `json:"ci"`
	Same     bool                `json:"same"` // the patch of the round before, so its checks were not repeated
	Try      string              `json:"-"`    // "try 2 of 3", for a step that did not end
	At       string              `json:"-"`
}

type spend struct {
	Name    string
	Calls   int
	In, Out int64
	USD     float64
	NoPrice bool // a model call without a price is in it
	Guesses int  // calls whose dollars are an estimate
}

func (s *spend) add(u contract.Usage) {
	s.Calls++
	s.In, s.Out, s.USD = s.In+u.InputTokens, s.Out+u.OutputTokens, s.USD+u.USD
	s.NoPrice = s.NoPrice || !u.Measured
	if u.Estimated {
		s.Guesses++
	}
}

// Guess says when dollars are no bill.
func (s *spend) Guess() string {
	switch s.Guesses {
	case 0:
		return ""
	case s.Calls:
		return guess
	}
	return "partly an " + guess
}

// row is one job as the log tells it.
type row struct {
	Job, State, Reason string
	Began, Last        string // times of the log
	Requests           []string
	Plan               *contract.Plan
	Lessons            []string
	Marks              [len(stations)]mark
	Rounds             []round
	Spend              spend
	Models             []*spend // by role and model

	try    string              // the last one, such as "try 2 of 3"
	told   bool                // a round or the CI said already what the next try is for
	before [len(stations)]mark // of the run before this one
	at     int                 // the station where the job is or stopped
}

func (j *row) Title() string {
	if j.Plan != nil && j.Plan.Scope != "" {
		return j.Plan.Scope
	}
	return "No plan yet"
}

// Rework is how often the writer had to try again.
func (j *row) Rework() (n int) {
	for _, r := range j.Rounds {
		n = max(n, r.Round)
	}
	return n
}

// Group sorts the jobs into what a person wants to know first.
func (j *row) Group() string {
	switch {
	case j.State == "waiting":
		return "waiting"
	case j.State == "running" || j.State == "approved":
		return "running"
	case j.State == "refused" || j.State == "failed" || j.State == "reverted":
		return "stopped"
	}
	return "done"
}

// Where names the station of a job that has not left the line.
func (j *row) Where() string {
	if j.Group() == "done" {
		return ""
	}
	return stations[j.at]
}

// set says what happened at a station. What was known about the later ones is of an earlier attempt.
func (j *row) set(station int, state, note string) {
	clear(j.Marks[station:])
	j.Marks[station] = mark{state, note}
	if state == "passed" && station+1 < len(stations) {
		station++
		if station < atMerge { // merging is up to somebody else
			j.Marks[station] = mark{"now", ""}
		}
	}
	j.at = station
}

// repair shows that a job goes on after a failed check or a failed CI: the writer gets the log and
// tries again. A job without a try left ends, so it is not running any more.
func (j *row) repair() {
	if j.State != "running" || j.at < atBuild || j.Marks[j.at].State != "failed" {
		return
	}
	why := j.Marks[j.at].Note
	what := "the writer repairs the change"
	if j.try != "" {
		what += ", " + j.try
	}
	j.Marks[atBuild], j.at = mark{"now", what}, atBuild
	j.Reason = strings.ToUpper(what[:1]) + what[1:] + ", because this failed: " + why
}

func verdict(ok bool) string {
	if ok {
		return "passed"
	}
	return "failed"
}

// rows returns every job, the newest first. Details that do not parse count as empty: the log has
// them from this program, but an old version may have written them.
func rows(recs []audit.Record) []*row {
	jobs := map[string]*row{}
	var out []*row
	for _, r := range recs {
		state, ended := strings.CutPrefix(r.Action, "job.")
		j := jobs[r.Job]
		if j == nil {
			if r.Action != "gate.start" && r.Action != "usage" && r.Action != "approval.wanted" && !ended { // whoever answers a plan gets to see its job
				continue
			}
			j = &row{Job: r.Job, State: "running", Began: r.At, Spend: spend{Name: r.Job}}
			jobs[r.Job] = j
			out = append(out, j)
		}
		if j.take(r, state, ended) {
			j.Last = r.At
		}
	}
	for _, j := range out {
		j.repair()
	}
	slices.SortStableFunc(out, func(a, b *row) int { return cmp.Compare(b.Last, a.Last) })
	return out
}

func (j *row) take(r audit.Record, state string, ended bool) bool {
	read := func(to any) { json.Unmarshal(r.Detail, to) }
	var d ports.Decision
	switch r.Action {
	case "gate.start":
		read(&d)
		j.before, j.Marks = j.Marks, [len(stations)]mark{}
		j.State, j.Reason, j.Began, j.Rounds, j.try = "running", "", r.At, nil, ""
		j.set(atStart, verdict(d.Allow), d.Reason)
	case "publish.resume": // the work of an earlier run goes on at the request
		j.State, j.Reason = "running", ""
		copy(j.Marks[atPlan:atRequest], j.before[atPlan:atRequest])
		j.at = atRequest
	case "plan":
		var p struct {
			Plan    contract.Plan `json:"plan"`
			Lessons []string      `json:"lessons"`
		}
		read(&p)
		j.State, j.Reason, j.Plan, j.Lessons = "running", "", &p.Plan, p.Lessons
		j.set(atPlan, "passed", p.Plan.Scope)
	case "gate.plan":
		read(&d)
		if d.Wait {
			j.set(atApproval, "waiting", d.Reason)
			break
		}
		j.State, j.Reason = "running", ""
		j.set(atApproval, verdict(d.Allow), d.Reason)
	case "approval.wanted":
		j.State, j.Reason = "waiting", "A person has to approve the plan" // also when an earlier approval does not count any more
		j.set(atApproval, "waiting", j.Reason)
	case "approval.answer":
		var a policy.Answered
		read(&a)
		if a.Approve {
			j.set(atApproval, "passed", "approved by "+a.By)
			j.Marks[atBuild] = mark{} // the next run builds
			j.State, j.Reason = "approved", "Approved by "+a.By+". The next run goes on with it."
		} else {
			j.State, j.Reason = "refused", "The plan was rejected by "+a.By+"."
			j.set(atApproval, "failed", "rejected by "+a.By)
		}
	case "round":
		n := round{At: r.At}
		read(&n)
		j.State, j.Reason = "running", ""
		j.Rounds, j.told = append(j.Rounds, n), n.Refused != ""
		switch {
		case n.Refused != "" && len(n.Evidence) == 0:
			j.set(atBuild, "failed", n.Refused)
		case n.Refused != "":
			j.set(atBuild, "passed", files(n.Files))
			j.set(atChecks, "failed", n.Refused)
		default:
			j.set(atBuild, "passed", files(n.Files))
			j.set(atChecks, "passed", "")
		}
	case "recover":
		var t struct {
			Step, Repo, Cause string
			Try, Limit        int
		}
		read(&t)
		j.try = fmt.Sprintf("try %d of %d", t.Try, t.Limit)
		at := slices.IndexFunc(stations[:], func(s string) bool { return strings.EqualFold(s, t.Step) })
		if told := j.told; at < 0 || told { // repair shows it
			j.told = false
			break
		}
		j.set(at, "now", j.try)
		j.State, j.Reason = "running", strings.ToUpper(j.try[:1])+j.try[1:]+", because this failed: "+t.Cause
		j.Rounds = append(j.Rounds, round{Repo: t.Repo, Try: j.try + " at " + stations[at], Refused: t.Cause, At: r.At})
	case "ci":
		n := round{At: r.At}
		read(&n)
		j.Reason, j.told = "", n.CI == "failed"
		if n.CI == "failed" {
			j.set(atChecks, "failed", "the CI of the request fails")
		} else if n.CI == "passed" {
			j.set(atChecks, "passed", "with the CI of the request")
		}
		j.Rounds = append(j.Rounds, n)
	case "gate.merge":
		read(&d)
		j.Marks[atMerge].Note = d.Reason
	case "autonomy.outcome":
		var o struct {
			Merged bool `json:"merged"`
		}
		read(&o)
		if o.Merged {
			j.State = "merged"
			j.set(atMerge, "passed", "merged")
		} else {
			j.State = "closed"
			j.set(atMerge, "failed", "closed without a merge")
		}
	case "autonomy.revert":
		var o struct {
			Practised bool `json:"practised"`
		}
		if read(&o); !o.Practised {
			j.State = "reverted"
			j.set(atMerge, "failed", "the merged change was taken back")
		}
	case "usage":
		var s audit.Spend
		read(&s)
		j.Spend.add(s.Usage)
		named(&j.Models, who(s)).add(s.Usage)
	default:
		if !ended {
			return strings.HasPrefix(r.Action, "autonomy.") || r.Action == "limit"
		}
		j.end(r, state)
	}
	return true
}

// end places the result of a run at the station where the job was.
func (j *row) end(r audit.Record, state string) {
	var d struct {
		Result struct {
			Requests []string `json:"requests"`
			Reason   string   `json:"reason"`
		} `json:"result"`
	}
	json.Unmarshal(r.Detail, &d)
	j.State, j.Reason = state, d.Result.Reason
	if len(d.Result.Requests) > 0 {
		j.Requests = d.Result.Requests
	}
	switch state {
	case "opened", "exists":
		if j.Marks[atMerge].State == "" { // a merge that is known already stays
			note := j.Marks[atMerge].Note
			j.set(atRequest, "passed", "")
			j.Marks[atMerge] = mark{"person", note}
		}
	case "refused", "failed":
		if j.Marks[j.at].State != "failed" {
			j.Marks[j.at] = mark{"failed", j.Reason}
		}
	case "waiting":
		j.Marks[j.at] = mark{"waiting", j.Reason}
	default: // planned, checked: the config asks for no more
		if j.Marks[j.at].State == "now" {
			j.Marks[j.at] = mark{}
		}
	}
}

func files(names []string) string {
	if len(names) == 1 {
		return "1 file changed"
	}
	return fmt.Sprintf("%d files changed", len(names))
}

// who names what used money. A program that writes plans, for example, does not say which model it asked.
func who(s audit.Spend) string {
	if s.Model == "" {
		return s.Role + " (model not named)"
	}
	return s.Role + ", " + s.Model
}

func named(list *[]*spend, name string) *spend {
	for _, s := range *list {
		if s.Name == name {
			return s
		}
	}
	*list = append(*list, &spend{Name: name})
	return (*list)[len(*list)-1]
}

// station is the head of one column of the line.
type station struct {
	Name          string
	Here, Stopped int
	Waits         bool // for a person
}

func heads(list []*row) (out [len(stations)]station) {
	for i, n := range stations {
		out[i].Name = n
	}
	for _, j := range list {
		switch j.Group() {
		case "running":
			out[j.at].Here++
		case "waiting":
			out[j.at].Here++
			out[j.at].Waits = true
		case "stopped":
			out[j.at].Stopped++
		}
	}
	return out
}

func when(at string) string {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}
