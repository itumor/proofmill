package results

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// Verdict says how much of a job the audit log proves.
type Verdict string

const (
	FullyProven  Verdict = "proven"
	PartlyProven Verdict = "partly proven"
	NotProven    Verdict = "not proven"
)

// The kinds of a gap.
const (
	SkippedCheck   = "skipped check"
	LineNoCheck    = "line without a check"
	UncheckedMerge = "unchecked merge"
	NotInLog       = "not in the log"
	OtherCommit    = "another commit"
	NoGreenCI      = "CI not passed"
	BrokeBefore    = "broke and healed"
	PassedBefore   = "passed before"
	OpenRevert     = "open revert"
)

// unrecorded is the result of a check that the log does not hold.
const unrecorded = "not recorded"

// Gap is one thing that is not proven.
type Gap struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Proof is the page that says how somebody can know that a job is right. All of it comes from the audit log.
type Proof struct {
	Log struct { // Prove is only asked about a log whose chain is intact
		Intact  bool   `json:"intact"`
		Records int    `json:"records"`
		Hash    string `json:"hash"` // of the last record, to compare with a copy outside
	} `json:"log"`
	Job       string   `json:"job"`
	Title     string   `json:"title,omitempty"`
	Verdict   Verdict  `json:"verdict"`
	Reasons   []string `json:"reasons"` // why it is not proven
	Gaps      []Gap    `json:"gaps"`
	Checklist []Wish   `json:"checklist"`
	Other     []Proved `json:"other_checks"` // those that cover no line
	Repos     []Landed `json:"repos"`
}

// Wish is one open checklist line of the ticket with the checks that cover it.
type Wish struct {
	Line   string   `json:"line"`
	Checks []Proved `json:"checks"`
}

// Proved is what the log holds about one check in one repo.
type Proved struct {
	Name    string `json:"name"`
	Repo    string `json:"repo,omitempty"`
	Result  string `json:"result"`           // passed, failed, skipped, not recorded
	Before  *int   `json:"before,omitempty"` // the exit code before the change, when the log has it
	After   *int   `json:"after,omitempty"`  // and with the change
	Commit  string `json:"commit,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// Landed is the way of the change in one repo.
type Landed struct {
	Repo    string `json:"repo"`
	Request string `json:"request,omitempty"`
	Commit  string `json:"commit,omitempty"` // the one that was checked

	Review struct {
		Result  string `json:"result"`
		Model   string `json:"model,omitempty"`
		Summary string `json:"summary,omitempty"`
	} `json:"review"`
	CI struct {
		State  string `json:"state"`
		Commit string `json:"commit,omitempty"`
	} `json:"ci"`
	Merge struct {
		Merged bool      `json:"merged"`
		By     string    `json:"by,omitempty"`
		Why    []string  `json:"why,omitempty"` // why it was allowed
		Commit string    `json:"commit,omitempty"`
		At     time.Time `json:"at,omitzero"`
	} `json:"merge"`
	Branch struct {
		State  string    `json:"state"` // healthy, broken, unclear, unchecked, not recorded
		Reason string    `json:"reason,omitempty"`
		Commit string    `json:"commit,omitempty"` // the one that the merge made
		Link   string    `json:"link,omitempty"`
		At     time.Time `json:"at,omitzero"`
	} `json:"target_branch"`

	evidence   []contract.Evidence // of the last accepted round
	before     []contract.Evidence // while the factory solves a conflict: those of the request as it was
	updating   bool
	tried      string   // the commit that the factory last tried to merge, unless the forge refused it
	reasons    []string // of that try
	gate, held string
	broke      bool
	ciBroke    time.Time // the CI of the target branch failed; only a look at that CI can say that it is well again
}

// boxed matches one open checklist line of a ticket, as features.plan.coverage reads it.
var boxed = regexp.MustCompile(`(?m)^[ \t]*- \[ \][ \t]+(\S.*)$`)

var (
	exits = regexp.MustCompile(`exit code (\d+), before the change (\d+)`)
	// The summary of the built-in review, and that of an external one.
	reviewers = []*regexp.Regexp{regexp.MustCompile(`^(.+): [a-z_]+, \d+ findings`), regexp.MustCompile(`^verdict \S+ by (.+)$`)}
)

const ciBroke = "the CI of the target branch failed after the merge"

// covers reports whether a check covers a line: the line holds the name of the check.
func covers(name, line string) bool {
	name = strings.TrimSpace(name)
	return name != "" && strings.Contains(strings.ToLower(line), strings.ToLower(name))
}

// proving is what is known while the log is read.
type proving struct {
	plan   *contract.Plan // the newest one; nil when the log has none that can be read
	ticket *contract.Ticket
	repos  map[string]*Landed // by the name in small letters
	order  []*Landed
	opened *Landed // the request that the next answer of the gates is about
}

func (p *proving) repo(name string) *Landed {
	key := strings.ToLower(name)
	if p.repos[key] == nil {
		l := &Landed{Repo: name}
		p.repos[key], p.order = l, append(p.order, l)
	}
	return p.repos[key]
}

// Prove says what the log proves about one job. It is a pure function of the records, which have to come from
// audit.Read: that refuses a log with a changed record.
func Prove(recs []audit.Record, key string) (*Proof, error) {
	var mine []audit.Record
	for _, r := range recs {
		if r.Job == key {
			mine = append(mine, r)
		}
	}
	var now time.Time // of the log, so that the same log always gives the same page
	if len(mine) > 0 {
		now, _ = time.Parse(time.RFC3339Nano, mine[len(mine)-1].At)
	}
	jobs := Of(mine, &config.Config{}, now)
	if len(jobs) == 0 {
		return nil, audit.Missing(recs, key, "record of a run")
	}
	p := proving{repos: map[string]*Landed{}}
	for _, r := range mine {
		p.take(r)
	}
	out := &Proof{Job: key, Title: jobs[0].title, Reasons: []string{}, Gaps: []Gap{}, Checklist: []Wish{}, Other: []Proved{}, Repos: []Landed{}}
	out.Log.Intact, out.Log.Records, out.Log.Hash = true, len(recs), recs[len(recs)-1].Hash
	out.judge(jobs[0], &p)
	return out, nil
}

// signal is what one look after the merge asked.
type signal struct {
	Kind string
	OK   bool
}

// take reads one record of the job. What it does not know is left out.
func (p *proving) take(r audit.Record) {
	at, _ := time.Parse(time.RFC3339Nano, r.At)
	var d struct {
		Repo, Head, Commit, CI, Reason, Why, Link string
		Round                                     *int
		Merged                                    bool
		Reasons                                   []string
		Signals                                   []signal
	}
	json.Unmarshal(r.Detail, &d) // what does not fit stays empty, and is a gap then
	switch r.Action {
	case "plan":
		var n struct {
			Plan   *contract.Plan
			Ticket *contract.Ticket
		}
		if json.Unmarshal(r.Detail, &n) != nil {
			n.Plan, n.Ticket = nil, nil
		}
		p.plan, p.ticket = n.Plan, n.Ticket
		for _, l := range p.order { // that was proven for an older plan
			l.evidence, l.before, l.updating, l.Commit, l.CI.State, l.CI.Commit = nil, nil, false, "", "", ""
		}
	case "round":
		var n struct {
			Repo, Refused string
			Evidence      []contract.Evidence
		}
		if json.Unmarshal(r.Detail, &n) != nil {
			for _, l := range p.order { // it may have replaced any of them
				l.evidence = nil
			}
		} else if n.Refused == "" {
			p.repo(n.Repo).evidence = n.Evidence
		}
	case "conflict.found":
		if l := p.repo(d.Repo); !l.updating { // a try that was cut off is found again
			l.before, l.updating = l.evidence, true
		}
	case "conflict.kept": // the update was given up, and the request is what it was
		if l := p.repo(d.Repo); l.updating {
			l.evidence, l.before, l.updating = l.before, nil, false
		}
	case "conflict.solved": // the CI has said nothing about this commit yet
		l := p.repo(d.Repo)
		l.before, l.updating, l.Commit, l.CI.State, l.CI.Commit = nil, false, d.Commit, "", ""
	case "ci":
		l := p.repo(d.Repo)
		l.CI.State, l.CI.Commit = d.CI, d.Head
		if d.Round != nil { // without one it is what stood on the branch, and somebody may have pushed that
			l.Commit = d.Head
		}
	case "gate.merge": // names no repo, but stands behind the record of its request when there is one
		for _, l := range p.order {
			if p.opened == nil || p.opened == l {
				l.gate = d.Reason
			}
		}
		p.opened = nil
	case "autonomy.opened":
		l := p.repo(d.Repo)
		l.Commit, l.held, p.opened = d.Head, "", l
	case "autonomy.held":
		p.repo(d.Repo).held = d.Why
	case "autonomy.merging":
		l := p.repo(d.Repo)
		l.tried, l.reasons = d.Head, d.Reasons
	case "autonomy.merge_failed":
		l := p.repo(d.Repo)
		l.tried, l.reasons = "", nil
	case "autonomy.outcome":
		l := p.repo(d.Repo)
		l.Merge.Merged, l.Merge.Commit = d.Merged, d.Head
		if d.Merged && d.Head != "" && d.Head == l.tried {
			l.Merge.By = "the factory"
		}
		if d.Merged && l.Merge.At.IsZero() {
			l.Merge.At = at
		}
	case "autonomy.main":
		if l := p.repo(d.Repo); d.CI == "failed" {
			l.Branch.State, l.Branch.Reason, l.Branch.At, l.broke, l.ciBroke = "broken", ciBroke, at, true, at
		} else if d.CI == "passed" {
			l.ciBroke = time.Time{}
		}
	case "request.state":
		p.request(r)
	default:
		if state, ok := strings.CutPrefix(r.Action, "after."); ok {
			// The records of a watch with targets have their reason in the signals, which Job.check reads.
			var j Job
			j.looked = map[string]bool{}
			j.check(r, state, at)
			l := p.repo(d.Repo)
			// Without signals it was the CI that was asked. A page or a cluster that is well says nothing about the CI.
			if state == "healthy" && (len(d.Signals) == 0 || slices.ContainsFunc(d.Signals, func(s signal) bool { return s.Kind == "pipeline" && s.OK })) {
				l.ciBroke = time.Time{}
			}
			l.Branch.State, l.Branch.Reason, l.Branch.Commit, l.Branch.Link, l.Branch.At = state, j.After[0].Reason, d.Commit, d.Link, at
			if state != "broken" && !l.ciBroke.IsZero() {
				l.Branch.State, l.Branch.Reason, l.Branch.At = "broken", ciBroke, l.ciBroke
			}
			l.broke = l.broke || state == "broken"
		}
	}
}

func (p *proving) request(r audit.Record) {
	var f struct {
		followed
		MergedBy string `json:"merged_by"`
	}
	if json.Unmarshal(r.Detail, &f); f.Reverts {
		return // the request that takes the change back
	}
	l := p.repo(f.Repo)
	l.Request = cmp.Or(f.URL, l.Request)
	if f.State == "open" && f.CI != "" {
		l.CI.State = f.CI
	}
	if l.Merge.Merged = f.State == "merged"; !l.Merge.Merged {
		return
	}
	if l.Merge.By == "" { // the forge knows the factory only by the name of its account
		l.Merge.By = f.MergedBy
	}
	if !f.MergedAt.IsZero() {
		l.Merge.At = f.MergedAt
	}
}

func (o *Proof) gap(kind, format string, a ...any) {
	if g := (Gap{kind, fmt.Sprintf(format, a...)}); !slices.Contains(o.Gaps, g) {
		o.Gaps = append(o.Gaps, g)
	}
}

func (o *Proof) no(format string, a ...any) {
	if why := fmt.Sprintf(format, a...); !slices.Contains(o.Reasons, why) {
		o.Reasons = append(o.Reasons, why)
	}
}

// judge fills the page from what the log holds, and gives the verdict.
func (o *Proof) judge(j *Job, p *proving) {
	var planned []*Landed
	if p.plan == nil {
		o.gap(NotInLog, "the log holds no plan of this job that can be read")
		p.plan = &contract.Plan{}
	}
	for _, c := range p.plan.Changes {
		if l := p.repo(c.Repo); !slices.Contains(planned, l) {
			planned = append(planned, l)
		}
	}
	shown := slices.Clone(planned)
	for _, l := range p.order { // of an older plan, but on the target branch all the same
		if !slices.Contains(shown, l) && (l.Merge.Merged || l.Branch.State != "") {
			shown = append(shown, l)
		}
	}

	forge := j.forge()
	switch forge {
	case "merged":
	case "reverted":
		o.no("the change was taken back after the merge")
	case "closed":
		o.no("a request was closed without a merge")
	default:
		o.no("the log does not show that the change is merged")
	}
	if len(shown) == 0 {
		o.gap(NotInLog, "the log does not say which repo the job changed")
	}

	o.checks(p, planned)
	for _, l := range shown {
		o.landed(l, forge == "merged" || forge == "reverted")
		o.Repos = append(o.Repos, *l)
	}
	if j.Revert != "" && forge == "merged" {
		o.gap(OpenRevert, "a request that takes the change back is still open: %s", j.Revert)
	}

	switch {
	case len(o.Reasons) > 0:
		o.Verdict = NotProven
	case len(o.Gaps) > 0:
		o.Verdict = PartlyProven
	default:
		o.Verdict = FullyProven
	}
}

// checks shows each checklist line with its checks, and then every check that covers none.
func (o *Proof) checks(p *proving, planned []*Landed) {
	switch {
	case p.ticket == nil:
		o.gap(NotInLog, "the log does not hold the text of the ticket, so nobody can compare it with the checks")
	default:
		for _, m := range boxed.FindAllStringSubmatch(p.ticket.Body, -1) {
			o.Checklist = append(o.Checklist, Wish{Line: strings.TrimSpace(m[1]), Checks: []Proved{}})
		}
		if len(o.Checklist) == 0 {
			o.gap(NotInLog, "the ticket has no open checklist line, so the log does not say what was wanted one by one")
		}
	}
	if len(p.plan.AcceptanceChecks) == 0 {
		o.gap(NotInLog, "the log holds no acceptance check of this job")
	}
	passed := false
	count := func(x Proved) {
		switch where := in(x.Repo); x.Result {
		case "passed":
			passed = passed || x.Name != "patch" // that one only looks at names and sizes
		case "failed":
			o.no("check %q%s failed", x.Name, where)
		case "skipped":
			o.gap(SkippedCheck, "check %q%s was skipped: %s", x.Name, where, x.Summary)
		default:
			o.gap(NotInLog, "the log holds no result of check %q%s", x.Name, where)
		}
	}
	names := map[string]bool{}
	for _, k := range p.plan.AcceptanceChecks {
		if id := k.Repo + "\x00" + k.Name; names[id] {
			continue
		} else {
			names[id] = true
		}
		var list []Proved
		for _, l := range planned {
			if k.Repo == "" || strings.EqualFold(k.Repo, l.Repo) {
				list = append(list, l.results(k.Name)...)
			}
		}
		for _, x := range list {
			if count(x); x.Result == "passed" && x.Before == nil {
				o.gap(NotInLog, "the log does not say how check %q%s ended before the change", x.Name, in(x.Repo))
			} else if x.Result == "passed" && *x.Before == 0 && !k.Regression {
				o.gap(PassedBefore, "check %q%s passed before the change too, so it does not show what the change did", x.Name, in(x.Repo))
			}
		}
		covered := false
		for i := range o.Checklist {
			if w := &o.Checklist[i]; covers(k.Name, w.Line) {
				w.Checks, covered = append(w.Checks, list...), true
			}
		}
		if !covered {
			o.Other = append(o.Other, list...)
		}
	}
	for _, w := range o.Checklist {
		if len(w.Checks) == 0 {
			o.gap(LineNoCheck, "no check of the plan covers the line %q", w.Line)
		}
	}
	for _, l := range planned {
		for _, e := range l.evidence {
			if e.Name == "review" || strings.HasPrefix(e.Name, "plan: ") || strings.HasPrefix(e.Name, ports.OfRepo(l.Repo, "")) {
				continue
			}
			x := l.proved(e.Name, e)
			count(x)
			o.Other = append(o.Other, x)
		}
	}
	if !passed {
		o.no("the log shows no check that passed")
	}
}

// results are the entries of one acceptance check. It can run twice, alone and together with the other repos.
func (l *Landed) results(name string) (out []Proved) {
	for _, e := range l.evidence {
		if e.Name == "plan: "+name || e.Name == ports.OfRepo(l.Repo, name) {
			out = append(out, l.proved(name, e))
		}
	}
	if len(out) == 0 {
		out = append(out, l.proved(name, contract.Evidence{Result: unrecorded}))
	}
	return out
}

func (l *Landed) proved(name string, e contract.Evidence) Proved {
	x := Proved{Name: name, Repo: l.Repo, Result: e.Result, Commit: l.Commit, Summary: e.Summary}
	if m := exits.FindStringSubmatch(e.Summary); m != nil {
		after, bad := strconv.Atoi(m[1])
		before, worse := strconv.Atoi(m[2])
		if bad == nil && worse == nil {
			x.Before, x.After = &before, &after
		}
	}
	return x
}

// landed judges the review, the CI, the merge and the target branch of one repo. What comes after a merge is
// only missed when there was one.
func (o *Proof) landed(l *Landed, merged bool) {
	where := in(l.Repo)
	if l.Commit == "" {
		o.gap(NotInLog, "the log does not say which commit was checked%s", where)
	}

	l.Review.Result = unrecorded
	for _, e := range l.evidence {
		if e.Name != "review" {
			continue
		}
		l.Review.Result, l.Review.Summary, l.Review.Model = e.Result, e.Summary, ""
		for _, r := range reviewers {
			if m := r.FindStringSubmatch(e.Summary); m != nil {
				l.Review.Model = m[1]
				break
			}
		}
	}
	switch {
	case l.Review.Result == "failed":
		o.no("the review%s failed", where)
	case l.Review.Result == "skipped":
		o.gap(SkippedCheck, "the review%s was skipped: %s", where, l.Review.Summary)
	case l.Review.Result != "passed":
		o.gap(NotInLog, "the log holds no review%s", where)
	case l.Review.Model == "":
		o.gap(NotInLog, "the log does not say which model did the review%s", where)
	}

	switch l.CI.State = cmp.Or(l.CI.State, unrecorded); {
	case l.CI.State == "failed":
		o.no("the CI of the request%s failed", where)
	case l.CI.State == unrecorded:
		o.gap(NotInLog, "the log does not say how the CI of the request%s ended", where)
	case l.CI.State != "passed":
		o.gap(NoGreenCI, "the CI of the request%s did not pass, its last state was %q", where, l.CI.State)
	case l.CI.Commit != "" && l.Commit != "" && l.CI.Commit != l.Commit:
		o.gap(OtherCommit, "the CI%s ran for commit %s, and the checks for %s", where, short(l.CI.Commit), short(l.Commit))
	}

	if l.Merge.Merged {
		if l.Merge.By == "the factory" {
			l.Merge.Why = l.reasons
		}
		if len(l.Merge.Why) == 0 && l.gate != "" {
			l.Merge.Why = []string{l.gate}
		}
		if l.held != "" && l.Merge.By != "the factory" {
			l.Merge.Why = append(l.Merge.Why, "the factory did not merge it by itself: "+l.held)
		}
	}
	if l.Branch.State == "broken" {
		o.no("the target branch%s broke after the merge: %s", where, cmp.Or(l.Branch.Reason, "the log has no reason"))
	}
	l.Branch.State = cmp.Or(l.Branch.State, unrecorded)
	if !merged {
		return
	}
	if !l.Merge.Merged {
		o.gap(NotInLog, "the log does not show the merge%s", where)
	} else {
		if l.Merge.By == "" {
			o.gap(NotInLog, "the log does not say who merged%s", where)
		}
		if len(l.Merge.Why) == 0 {
			o.gap(NotInLog, "the log does not say why the merge%s was allowed", where)
		}
		if l.Merge.Commit == "" {
			o.gap(NotInLog, "the log does not say which commit of the request%s was merged", where)
		} else if l.Commit != "" && l.Merge.Commit != l.Commit {
			o.gap(OtherCommit, "commit %s was merged%s, and the checks ran for %s", short(l.Merge.Commit), where, short(l.Commit))
		}
	}
	switch l.Branch.State {
	case "broken":
	case "healthy":
		if l.broke {
			o.gap(BrokeBefore, "the target branch%s broke after the merge and was healthy again later", where)
		}
	case unrecorded:
		o.gap(UncheckedMerge, "nobody looked at the target branch%s after the merge", where)
	default:
		o.gap(UncheckedMerge, "the target branch%s has no clear state after the merge, it is %s: %s", where, l.Branch.State, cmp.Or(l.Branch.Reason, "the log has no reason"))
	}
}

func in(repo string) string {
	if repo == "" {
		return ""
	}
	return " in " + repo
}

func short(commit string) string { return commit[:min(12, len(commit))] }

// Text prints the page for people.
func (o *Proof) Text(w io.Writer) error {
	line := func(s string) string { return Plain(strings.Join(strings.Fields(s), " ")) }
	var b strings.Builder
	say := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	list := func(checks []Proved) {
		for _, x := range checks {
			say("    %-12s  %s", line(x.Result), line(x.Name+in(x.Repo)))
			if x.Before != nil && x.After != nil {
				say("                  before the change: exit code %d, after: exit code %d", *x.Before, *x.After)
			}
			if x.Summary != "" && (x.Before == nil || x.Result != "passed") {
				say("                  %s", line(x.Summary))
			}
			say("                  commit: %s", cmp.Or(line(x.Commit), "unknown"))
		}
	}
	say("audit log: intact, %d records, the last one is %s", o.Log.Records, line(o.Log.Hash))
	say("%s  %s", line(o.Job), line(o.Title))
	say("verdict: %s", o.Verdict)
	for _, r := range o.Reasons {
		say("  because %s", line(r))
	}
	if len(o.Gaps) > 0 {
		say("gaps: %d", len(o.Gaps))
	}
	for _, g := range o.Gaps {
		say("  %s: %s", g.Kind, line(g.Text))
	}
	say("\nChecklist of the ticket")
	if len(o.Checklist) == 0 {
		say("  no line")
	}
	for _, x := range o.Checklist {
		say("  - %s", line(x.Line))
		if len(x.Checks) == 0 {
			say("    no check covers this line")
		}
		list(x.Checks)
	}
	if len(o.Other) > 0 {
		say("\nOther checks")
		list(o.Other)
	}
	for _, l := range o.Repos {
		say("\n%s", strings.TrimSpace(line(l.Repo)+"  "+line(l.Request)))
		say("  review: %s, model: %s", line(l.Review.Result), cmp.Or(line(l.Review.Model), "unknown"))
		if l.Review.Summary != "" {
			say("    %s", line(l.Review.Summary))
		}
		say("  CI: %s", line(l.CI.State))
		if !l.Merge.Merged {
			say("  merge: none in the log")
		} else {
			say("  merge: by %s%s, commit %s", cmp.Or(line(l.Merge.By), "somebody whom the log does not name"), when(l.Merge.At), cmp.Or(line(l.Merge.Commit), "unknown"))
			for _, y := range l.Merge.Why {
				say("    allowed: %s", line(y))
			}
		}
		say("  target branch: %s%s", line(l.Branch.State), when(l.Branch.At))
		for _, s := range []string{l.Branch.Reason, l.Branch.Link} {
			if s != "" {
				say("    %s", line(s))
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func when(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return " at " + at.UTC().Format("2006-01-02 15:04 UTC")
}

func proof(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("proof", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "for a program: the same page")
	if err := fs.Parse(args); err != nil {
		return err
	}
	key := fs.Arg(0)
	if fs.NArg() > 1 { // the flag may also stand behind the job
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("proof does not know %q", fs.Arg(0))
		}
	}
	if key == "" {
		return errors.New("proof needs the name of one job")
	}
	recs, err := records(e.Data) // fails when a record was changed, so there is no page then
	if err != nil {
		return err
	}
	p, err := Prove(recs, key)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(p)
	}
	return p.Text(os.Stdout)
}
