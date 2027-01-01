package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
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
	LastStep string              `json:"-"`    // of the writer that failed before this try: text of a model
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
	Named              string // the title of the ticket
	Lessons            []string
	Marks              [len(stations)]mark
	Rounds             []round
	Spend              spend
	Models             []*spend // by role and model
	Ticket             ticket
	Conflicts          []fight // of every run, because a conflict often comes long after the job

	seen   []afterwards.Followed // what the forge said last about each request, also about reverts
	try    string                // the last one, such as "try 2 of 3"
	told   bool                  // a round or the CI said already what the next try is for
	before [len(stations)]mark   // of the run before this one
	at     int                   // the station where the job is or stopped
	calm   func()                // puts back what the page said before the forge went away
}

// fight is one step in solving a merge conflict: the conflict, a try or the end.
type fight struct {
	router.Conflict
	Title, At string
	LastStep  string // of the writer that failed before this try
}

func (j *row) conflict(r audit.Record, c router.Conflict) {
	f := fight{Conflict: c, At: r.At}
	switch r.Action {
	case "conflict.found":
		f.Title = "The newest base branch does not fit the request"
		if len(c.Files) == 0 {
			f.Title += ", and git can solve it alone"
		}
		j.State, j.Reason = "running", "The factory solves a merge conflict"
		j.set(atRequest, "now", "merge conflict")
	case "conflict.solved":
		f.Title = "Solved by git alone"
		if c.By == "writer" {
			f.Title = "Solved by the writer"
		}
		if c.Extra {
			f.Title += ", in one attempt more than the tries of the job, because a person asked for it"
		}
		j.set(atRequest, "passed", "")
	case "conflict.kept":
		f.Title = "A person has to solve it"
		j.set(atRequest, "passed", "")
	case "conflict.waits":
		f.Title = "It waits for the person who has to merge the request"
		j.set(atRequest, "passed", "")
	case "conflict.asked":
		f.Title = r.Actor + " asked the factory to solve it"
	}
	j.Conflicts = append(j.Conflicts, f)
}

// ticket is what the factory did with the ticket after the merge: closed, parted, opened, kept or failed.
type ticket struct{ State, Reason, At string }

func (t ticket) Text() string {
	return map[string]string{
		"closed": "closed, because every request is merged",
		"parted": "open, because only a part of it is done",
		"opened": "open again, because the change was taken back",
		"kept":   "left as it is",
		"failed": "not changed, because the tracker refused. The factory tries again",
	}[t.State]
}

// merge is one request, with the last answer of the forge.
type merge struct {
	afterwards.Followed
	Age     string // of the answer
	Problem string // of the last question
}

// Mark is the sign in front of a request.
func (m merge) Mark() mark {
	switch {
	case m.State == "merged":
		return mark{"passed", ""}
	case m.State == "closed" || m.Conflict || m.CI == "failed":
		return mark{"failed", ""}
	case m.State == "":
		return mark{}
	}
	return mark{"person", ""}
}

func (m merge) Text() string {
	switch m.State {
	case "":
		return "The forge was not asked yet"
	case "closed":
		return "Closed without a merge"
	case "merged":
		text := "Merged"
		if !m.MergedAt.IsZero() {
			text += " " + when(m.MergedAt.Format(time.RFC3339))
		}
		if m.MergedBy != "" {
			text += " by " + m.MergedBy
		}
		return text
	}
	text := "Open"
	if s := map[string]string{"pending": "checks running", "passed": "checks passed", "failed": "checks failed"}[m.CI]; s != "" {
		text += ", " + s
	}
	if m.Conflict {
		text += ", conflict with the target branch"
	}
	if m.Approved > 0 {
		text += ", approved"
	}
	return text
}

// merges lists the requests of a job and its reverts.
func (j *row) merges(asked map[string]afterwards.Asked, now time.Time) []merge {
	var out []merge
	add := func(f afterwards.Followed) {
		a := asked[f.URL]
		m := merge{Followed: f, Problem: a.Problem}
		if !a.At.IsZero() {
			m.Age = age(now.Sub(a.At))
		}
		out = append(out, m)
	}
	for _, u := range j.Requests {
		add(j.answer(u))
	}
	for _, f := range j.seen {
		if f.Reverts {
			add(f)
		}
	}
	return out
}

func (j *row) answer(url string) afterwards.Followed {
	for _, f := range j.seen {
		if f.URL == url {
			return f
		}
	}
	return afterwards.Followed{URL: url}
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute ago"
	case d < time.Hour:
		return count(int(d.Minutes()), "minute", "minutes") + " ago"
	case d < 48*time.Hour:
		return count(int(d.Hours()), "hour", "hours") + " ago"
	}
	return count(int(d.Hours()/24), "day", "days") + " ago"
}

// Title is the title of the ticket. Without one, as in an old log, it is what the plan says, which can be long.
func (j *row) Title() string {
	if j.Named != "" {
		return j.Named
	}
	if j.Plan != nil && j.Plan.Scope != "" {
		return j.Plan.Scope
	}
	return "No plan yet"
}

// scope is what the plan says, so that a search finds its words too.
func (j *row) scope() string {
	if j.Plan == nil {
		return ""
	}
	return j.Plan.Scope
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
	case j.State == "waiting" && !j.turn():
		return "waiting"
	case j.State == "waiting" || j.State == "running" || j.State == "approved":
		return "running"
	case j.State == "refused" || j.State == "failed" || j.State == "reverted":
		return "stopped"
	}
	return "done"
}

// turn says that the job waits for another ticket or another factory and not for a person.
func (j *row) turn() bool {
	return j.State == "waiting" && (results.Elsewhere(j.Reason) || results.InOrder(j.Reason) && !results.ByPerson(j.Reason))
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

// merged places the answers of the forge at the last station, when the last run left a request.
func (j *row) merged() {
	if !slices.Contains([]string{"opened", "exists", "merged", "closed"}, j.State) || len(j.Requests) == 0 {
		return
	}
	n, lost, open := 0, 0, []string(nil)
	var last merge
	for _, u := range j.Requests {
		switch f := j.answer(u); f.State {
		case "merged":
			n, last = n+1, merge{Followed: f}
		case "closed":
			lost++
		case "open":
			open = append(open, merge{Followed: f}.Text())
		}
	}
	back := slices.ContainsFunc(j.seen, func(f afterwards.Followed) bool { return f.Reverts && f.State == "merged" })
	all := len(j.Requests)
	switch {
	case back:
		j.State = "reverted"
		j.set(atMerge, "failed", "the merged change was taken back")
	case lost > 0:
		j.State = "closed"
		note := "closed without a merge"
		if all > 1 {
			note = fmt.Sprintf("%d of %d requests closed without a merge", lost, all)
		}
		j.set(atMerge, "failed", note)
	case n == all:
		j.State = "merged"
		note := last.Text()
		if all > 1 {
			note = fmt.Sprintf("all %d requests are merged", all)
		}
		j.set(atMerge, "passed", note)
	case n > 0:
		j.State = "opened" // one of them may have counted for autonomy already
		j.set(atMerge, "person", fmt.Sprintf("%d of %d requests are merged", n, all))
	case len(open) > 0:
		note := open[0]
		if all > 1 {
			note = fmt.Sprintf("%d requests are open", len(open))
		}
		if why := j.Marks[atMerge].Note; why != "" {
			note += ". " + why
		}
		j.Marks[atMerge].Note = note
	}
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
		r.Job = results.Spender(r)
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
		j.merged()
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
			Ticket  struct{ Title string }
		}
		read(&p)
		j.Named = p.Ticket.Title
		j.State, j.Reason, j.Plan, j.Lessons = "running", "", &p.Plan, p.Lessons
		j.set(atPlan, "passed", p.Plan.Scope)
	case "replan":
		var p struct {
			Plan, Limit int
			Cause       string
			Outdated    bool
		}
		read(&p)
		note, why := fmt.Sprintf("new plan %d of %d", p.Plan, p.Limit), "no change for the old one got through"
		if p.Outdated {
			note, why = "new plan", "the old one is out of date"
		}
		j.Marks = [len(stations)]mark{atStart: j.Marks[atStart]}
		j.set(atPlan, "now", note)
		j.State, j.Reason = "running", "N"+note[1:]+", because "+why+": "+p.Cause
		j.Rounds = append(j.Rounds, round{Try: note, Refused: p.Cause, At: r.At})
	case "ticket.gone":
		read(&d)
		if j.State == "refused" || j.State == "failed" {
			j.State, j.Reason = "closed", "Nobody has to do anything, because "+d.Reason+"."
		}
		return false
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
			LastStep          string `json:"last_step"`
		}
		read(&t)
		j.try = fmt.Sprintf("try %d of %d", t.Try, t.Limit)
		if t.Step == "conflict" {
			j.Conflicts = append(j.Conflicts, fight{router.Conflict{Repo: t.Repo, Reason: t.Cause}, "T" + j.try[1:] + ", because of this", r.At, t.LastStep})
			break
		}
		at := slices.IndexFunc(stations[:], func(s string) bool { return strings.EqualFold(s, t.Step) })
		if told := j.told && t.LastStep == ""; at < 0 || told { // repair shows it, but not that a writer failed
			j.told = false
			break
		}
		j.set(at, "now", j.try)
		j.State, j.Reason = "running", strings.ToUpper(j.try[:1])+j.try[1:]+", because this failed: "+t.Cause
		j.Rounds = append(j.Rounds, round{Repo: t.Repo, Try: j.try + " at " + stations[at], Refused: t.Cause, LastStep: t.LastStep, At: r.At})
	case "forge.away":
		var a struct {
			Cause string
			Until time.Time
		}
		read(&a)
		state, reason, marks, at := j.State, j.Reason, j.Marks, j.at
		j.calm = func() { j.State, j.Reason, j.Marks, j.at = state, reason, marks, at }
		j.set(atRequest, "now", "waits for the forge")
		j.State, j.Reason = "running", "Waits for the forge, until "+a.Until.UTC().Format("15:04 UTC")+" at the latest: "+a.Cause
	case "forge.back":
		if j.calm != nil {
			j.calm()
		}
	case "conflict.found", "conflict.solved", "conflict.kept", "conflict.waits", "conflict.asked":
		var c router.Conflict
		read(&c)
		j.conflict(r, c)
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
	case "autonomy.held":
		var o struct{ Why string }
		read(&o)
		j.Marks[atMerge].Note = "a person merges for now: " + o.Why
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
	case "request.state":
		var f afterwards.Followed
		read(&f)
		if i := slices.IndexFunc(j.seen, func(o afterwards.Followed) bool { return o.URL == f.URL }); i >= 0 {
			j.seen[i] = f
		} else {
			j.seen = append(j.seen, f)
		}
		return f.State != "open" // checks that come and go are no news about the job
	case "ticket.closed", "ticket.parted", "ticket.opened", "ticket.kept", "ticket.failed":
		j.Ticket = ticket{State: strings.TrimPrefix(r.Action, "ticket."), At: r.At}
		read(&j.Ticket)
		return false
	case "usage":
		var s audit.EffortSpend
		read(&s)
		j.Spend.add(s.Usage)
		name := who(s.Spend)
		if s.Effort != "" {
			name += ", thinking " + s.Effort
		}
		named(&j.Models, name).add(s.Usage)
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
		if results.Elsewhere(j.Reason) { // its work goes on there, or begins again here when that factory is silent
			j.State, j.Marks[j.at] = "waiting", mark{"waiting", j.Reason}
			break
		}
		if results.Withdrawn(j.Reason) {
			j.State = "closed"
		}
		if j.Marks[j.at].State != "failed" {
			j.Marks[j.at] = mark{"failed", j.Reason}
		}
	case "waiting":
		if results.InOrder(j.Reason) { // its plan is approved, also when an earlier run said so
			for i := atPlan; i < atBuild; i++ {
				if j.Marks[i].State != "passed" {
					j.Marks[i] = mark{"passed", ""}
				}
			}
			j.at = atBuild
		}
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
