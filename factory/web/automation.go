package web

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

// merging says in words who merges.
var merging = map[string]string{"propose": "a person", "auto": "the factory, after it has earned trust", "auto_now": "the factory, as soon as everything passes", "": "as in the file"}

// guarded classes in words. A class of the company keeps its name.
var guardedNames = map[string]string{"data_deletion": "deleting data or infrastructure", "identity_access": "identity and access", "network_exposure": "network exposure",
	"secrets": "secrets", "production_database": "changes of a production database", "factory_policy": "the policy of the factory itself", "ci_config": "the configuration of the CI"}

// guardedWords names the protected classes that a person decides about in r.
func guardedWords(c *config.Config, r config.Route) string {
	var out []string
	for _, class := range c.Protected() {
		if !r.Asks(class) {
			out = append(out, className(class))
		}
	}
	return strings.Join(out, ", ")
}

func className(class string) string {
	if class == config.Unclassified {
		return "changes that the factory cannot place"
	}
	return cmp.Or(guardedNames[class], class)
}

// risks says what can happen when no person looks at a change of a class.
var risks = map[string]string{
	"data_deletion":       "Data or servers that a wrong change deletes are gone. Nothing in the factory brings them back.",
	"identity_access":     "A wrong change can lock everybody out, or give a stranger the rights of an admin.",
	"network_exposure":    "A wrong change can open a database or an internal page to the internet.",
	"production_database": "A wrong change can lock or damage the database that your customers use.",
	"ci_config":           "A wrong change can turn off the checks that all later changes need, or hand their secrets to strangers.",
	config.Unclassified:   "This holds every file that the factory does not know, such as YAML, Terraform and scripts, so nearly anything can be in it.",
}

// decider is one row of the page: a class, and who decides about it.
type decider struct {
	Class, Name string
	Field       string // of the form
	Second      bool   // the choice that the form shows
	Only        string // why a person always decides, or ""
	Back        string // why a person decides again although the settings say something else, or ""
	Waited      string // how many requests waited for a person
	Risk        string
}

func whoField(class string) string { return "who_" + class }

// deciders returns a row for each class that waits for a person when nobody chose anything else.
func deciders(c *config.Config, n int, a config.Automation, recs []audit.Record, now time.Time) (out []decider) {
	state, waited := autonomy.Replay(recs, false), waits(c, c.Routes[n], recs, now.AddDate(0, 0, -days))
	for _, class := range c.Guarded() {
		d := decider{Class: class, Name: className(class), Field: whoField(class), Second: a.Who[class] == config.SecondReview, Only: config.PersonOnly(class),
			Waited: count(waited[class], "request", "requests"), Risk: risks[class]}
		if slices.Contains(c.ExtraProtected, class) {
			d.Risk = "Only plans name this class of your company, and no rule finds its places in a change. Without a place there is nothing to ask about, so a person decides also with a second review."
		}
		if b := state.WentBack(c, c.Routes[n], class); b != nil {
			d.Back = period(b.Why)
		}
		out = append(out, d)
	}
	return out
}

// waits counts the requests in the repos of r that waited for a person since a day, by class.
func waits(c *config.Config, r config.Route, recs []audit.Record, since time.Time) map[string]int {
	type waiting struct {
		classes  []string
		here     bool
		requests int
	}
	jobs := map[string]*waiting{}
	here := func(repo string) bool {
		return slices.ContainsFunc(r.To.Repos, func(x string) bool { return strings.EqualFold(x, repo) })
	}
	for _, rec := range recs {
		j := jobs[rec.Job]
		if j == nil {
			j = &waiting{}
			jobs[rec.Job] = j
		}
		switch rec.Action {
		case "plan":
			var d struct{ Plan contract.Plan }
			if json.Unmarshal(rec.Detail, &d) == nil {
				j.classes = []string{d.Plan.RiskClass}
				j.here = slices.ContainsFunc(d.Plan.Changes, func(x contract.Change) bool { return here(x.Repo) })
			}
		case "job.opened":
			var d struct {
				Result struct{ Requests []string }
			}
			at, err := time.Parse(time.RFC3339Nano, rec.At)
			if err == nil && !at.Before(since) && json.Unmarshal(rec.Detail, &d) == nil {
				j.requests = max(1, len(d.Result.Requests))
			}
		}
	}
	for _, u := range autonomy.Replay(recs, false).Units {
		j := jobs[u.Job]
		if j == nil {
			continue
		}
		if u.Ours && u.Merged {
			j.requests = 0 // no person had to merge it
		}
		j.here = j.here || here(u.Repo)
		j.classes = append(j.classes, u.Class)
		if u.Second != nil {
			j.classes = append(j.classes, u.Second.Classes...)
		}
	}
	out := map[string]int{}
	for _, j := range jobs {
		slices.Sort(j.classes)
		for _, class := range slices.Compact(j.classes) {
			if j.here && slices.Contains(c.Guarded(), class) {
				out[class] += j.requests
			}
		}
	}
	return out
}

// deciding is what the form says about each class. A form without a row, such as one of an older page, changes nothing.
func deciding(v *visit, c *config.Config, was config.Automation) map[string]string {
	var out map[string]string
	for _, class := range c.Guarded() {
		says := was.Who[class]
		if _, there := v.r.PostForm[whoField(class)]; there {
			says = field(v, whoField(class))
		}
		if says == "" || says == config.Person {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[class] = says // EditAutomation refuses what nobody may choose
	}
	return out
}

// state is what the factory does now, for the top of a page.
type state struct {
	Stopped   *control.Order
	Watch     *control.Watch
	Running   bool // this panel started a run
	Last      string
	MayStart  bool
	MayStop   bool
	Used      float64 // US dollars of today
	Guess     string  // says when they are no bill
	Limit     float64
	Unlimited string // a warning
	Here      bool   // on the page Automation itself
	Light     []light
}

// light is a project that asks to run without people and does not.
type light struct {
	N         int
	Name, Why string
}

// period makes a sentence of words that may be one already.
func period(why string) string { return capital(strings.TrimSuffix(why, ".")) + "." }

// protections are what the dark turns on besides auto mode.
var protections = []string{
	"a job waits while an open request changes the same files",
	"a job ends when it makes a refused change again",
	"the scenarios of the repo run",
	"each line of the checklist in a ticket needs a check",
	"the breaker and the switch to another model after an outage, both for the whole factory",
}

func (s *server) state(v *visit) state {
	s.mu.Lock()
	running, last := s.running, s.lastRun
	s.mu.Unlock()
	c := s.config()
	x := state{Stopped: control.Stopped(s.env.Data), Watch: control.Watching(s.env.Data), Running: running, Last: last,
		MayStart: s.start != nil && v.may(ports.AuthRequest{Action: "start"}).Allow, MayStop: v.may(ports.AuthRequest{Action: "cancel"}).Allow, Limit: c.Limit("usd_per_day")}
	today, used := time.Now().UTC().Format(time.DateOnly), &spend{}
	for _, r := range slices.Backward(v.recs) {
		if !strings.HasPrefix(r.At, today) {
			break
		}
		var d audit.Spend
		if r.Action == "usage" && json.Unmarshal(r.Detail, &d) == nil {
			used.add(d.Usage)
		}
	}
	if slices.ContainsFunc(c.Routes, func(r config.Route) bool { return r.AutoMode || r.WantsDark() }) {
		x.Unlimited = unlimited(c)
	}
	for i, r := range c.Routes {
		if why, _ := autonomy.WhyLight(c, i, v.recs, time.Now()); why != "" {
			x.Light = append(x.Light, light{i, routeName(r), period(why)})
		}
	}
	x.Used, x.Guess = used.USD, used.Guess()
	return x
}

// unlimited warns of each amount that has no limit while the factory works alone.
func unlimited(c *config.Config) string {
	run, day := math.IsInf(c.Limit("usd_per_run"), 1), math.IsInf(c.Limit("usd_per_day"), 1)
	project := !math.IsInf(c.Limit("usd_per_project_day"), 1)
	switch {
	case run && day && project:
		return "Auto mode has no limit for the money of a job, nor for a day of the whole factory. Only the amount of each project for a day stops the cost."
	case run && day:
		return "Auto mode has no limit for the money: neither for a job nor for a day. Nothing in the factory stops the cost."
	case day && project:
		return "Auto mode has no limit for the money of a day of the whole factory. Only each job and each project has its limit."
	case day:
		return "Auto mode has no limit for the money of a day. Only each job has its limit, and the factory starts one job after the other."
	case run:
		return "Auto mode has no limit for the money of a job. One that goes wrong can use up the whole amount of the day."
	}
	return ""
}

// summary is what somebody wants to know who was away.
type summary struct{ Merged, Second, Waiting, Failed []told }

type told struct {
	Job, Title, Why, At string
	URL                 string
}

const newest = 5 // of each kind on the start page

func summed(recs []audit.Record, all []*row) (out summary) {
	alone := map[string]bool{}
	second := map[string][]string{} // the classes of a job that no person decided about
	refused := map[string]bool{}    // the forge refused the last try, so a person merged it
	for _, r := range recs {
		if r.Action == "autonomy.merging" || r.Action == "autonomy.merge_failed" {
			refused[r.Job] = r.Action == "autonomy.merge_failed"
		}
	}
	for _, u := range autonomy.Replay(recs, false).Units {
		if u.Ours && u.Merged && !refused[u.Job] {
			alone[u.Job] = true
			if u.Second != nil {
				second[u.Job] = append(second[u.Job], u.Second.Classes...)
			}
		}
	}
	for _, j := range all { // the newest first
		one := told{Job: j.Job, Title: j.Title(), Why: j.Reason, At: j.Last}
		if len(j.Requests) > 0 {
			one.URL = j.Requests[0]
		}
		switch {
		case j.Group() == "waiting":
			out.Waiting = append(out.Waiting, one)
		case j.State == "refused" || j.State == "failed":
			out.Failed = append(out.Failed, one)
		case j.State == "merged" && second[j.Job] != nil:
			var names []string
			for _, class := range second[j.Job] {
				names = append(names, className(class))
			}
			one.Why = capital(strings.Join(names, ", ")) + ": a second review said yes, and no person looked at it"
			out.Second = append(out.Second, one)
		case j.State == "merged" && alone[j.Job]:
			one.Why = ""
			out.Merged = append(out.Merged, one)
		case (j.State == "opened" || j.State == "exists") && j.Marks[atMerge].State == "person":
			one.Why = cmp.Or(j.Marks[atMerge].Note, "a person merges the request")
			out.Waiting = append(out.Waiting, one)
		}
	}
	return out
}

// Few is the start of a list, for the start page.
func (summary) Few(l []told) []told { return l[:min(len(l), newest)] }

func (summary) Rest(l []told) int { return max(0, len(l)-newest) }

// chosen finds the project that the address or a form names. Without a number it is the first.
func chosen(v *visit, c *config.Config) (int, bool) {
	x := v.r.FormValue("n")
	if x == "" {
		x = "0"
	}
	n, err := strconv.Atoi(x)
	return n, err == nil && n >= 0 && n < len(c.Routes)
}

func (s *server) automationForm(v *visit) {
	s.mu.Lock()
	c, rev := s.env.Config, s.revision
	s.mu.Unlock()
	n, ok := chosen(v, c)
	if !ok {
		s.say(v.w, http.StatusNotFound, "There is no such project.")
		return
	}
	a := c.Routes[n].Automation()
	tries := ""
	if a.Recover != nil {
		tries = strconv.Itoa(*a.Recover)
	}
	s.automation(v, http.StatusOK, c, rev, n, a, tries, "")
}

func (s *server) automation(v *visit, status int, c *config.Config, rev string, n int, a config.Automation, tries, wrong string) {
	type project struct {
		N    int
		Name string
		Auto bool
		Dark bool
	}
	var list []project
	for i, r := range c.Routes {
		list = append(list, project{i, routeName(r), r.Alone(), r.WantsDark()})
	}
	was, doing := c.Routes[n].Automation(), s.state(v)
	doing.Here = true
	conflicts, now := config.Can["resolve_conflicts"], config.Can["auto_now"]
	single := c.Routes[n]
	single.AutoMode, single.Mode = false, "" // the choice names the level that counts again without auto mode
	why, _ := autonomy.WhyLight(c, n, v.recs, time.Now())
	if why != "" {
		why = period(why)
	}
	open := asked(c, n, v.recs)
	s.form(v, status, "automation", "Automation of "+routeName(c.Routes[n]), map[string]any{"N": n, "Revision": rev, "A": a, "Tries": tries, "Default": number(c.Limit("repair_rounds")),
		"MaxTries": config.MaxRecover, "Projects": list, "Wrong": wrong, "MayChange": s.mayChange(v) && !c.FromBase(n), "Base": c.FromBase(n), "State": doing, "Guarded": guardedWords(c, c.Routes[n]), "Deciders": deciders(c, n, a, v.recs, time.Now()), "AtOnce": c.Routes[n].MayMerge() == 2,
		"Locked": s.locked(v, c, n), "MayUnlock": s.mayChange(v), "NoConflicts": !conflicts, "NoNow": !now, "NoAuto": !conflicts || !now, "FileMerge": was.Merge == "", "FileLevel": single.Level("code", c.Protected()),
		"Light": why, "Open": open, "Protections": protections, "OffDark": (!conflicts || !now || len(open) > 0) && was.Mode == "",
		"OffConflicts": !conflicts && !was.Conflicts, "OffNow": !now && was.Merge != "auto_now", "OffAuto": (!conflicts || !now) && !was.Auto})
}

// asked returns the conditions that are open for project n, as if its settings asked for the dark.
func asked(c *config.Config, n int, recs []audit.Record) []string {
	would := *c
	would.Routes = slices.Clone(c.Routes)
	would.Routes[n].Mode = "dark"
	return autonomy.OpenConditions(&would, n, recs, time.Now())
}

// goDark turns the dark on for project n, or returns what is open as an error.
func (s *server) goDark(v *visit, c *config.Config, n int) error {
	recs, err := s.log.Records()
	if err != nil {
		return err
	}
	open, err := autonomy.GoDark(c, n, recs, s.recorder(v), time.Now())
	if err == nil && len(open) > 0 {
		err = errors.New("the project does not run without people, because a condition is open: " + strings.Join(open, " "))
	}
	return err
}

func (s *server) recorder(v *visit) autonomy.Record {
	return func(action, job string, detail any) error {
		_, err := s.log.Append(v.who.ID, action, job, detail)
		return err
	}
}

func (s *server) automationChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	n, ok := chosen(v, c)
	if !ok {
		s.say(v.w, http.StatusBadRequest, "There is no such project.")
		return
	}
	if v.r.PostFormValue("step") == "merge-again" {
		s.mergeAgain(v, c, n)
		return
	}
	if v.r.PostFormValue("step") == "dark-again" {
		if !s.allowed(v, ports.AuthRequest{Action: "configure"}) {
			return
		}
		if err := s.goDark(v, c, n); err != nil {
			s.say(v.w, http.StatusConflict, sentence(err))
			return
		}
		http.Redirect(v.w, v.r, "/setup/automation?n="+strconv.Itoa(n), http.StatusSeeOther)
		return
	}
	rev, step, tries := v.r.PostFormValue("revision"), v.r.PostFormValue("step"), field(v, "recover")
	on := func(name string) bool { return v.r.PostFormValue(name) == "on" }
	a := config.Automation{Conflicts: on("resolve_conflicts"), Repair: on("repair_main"), Merge: field(v, "merge"), Close: on("close_ticket"), Auto: on("auto_mode"), Mode: field(v, "mode")}
	a.Who = deciding(v, c, c.Routes[n].Automation())
	var err error
	if tries != "" {
		x, bad := strconv.Atoi(tries)
		if a.Recover = &x; bad != nil {
			err = fmt.Errorf("the number of tries must be a whole number from 0 to %d", config.MaxRecover)
		}
	}
	if step == "back" {
		s.automation(v, http.StatusOK, c, rev, n, a, tries, "")
		return
	}
	var d *config.Draft
	if err == nil {
		d, err = config.EditAutomation(s.current().File, rev, n, a, s.changes())
	}
	if errors.Is(err, config.ErrChanged) || errors.Is(err, config.ErrBase) {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	} else if err != nil {
		s.automation(v, http.StatusUnprocessableEntity, c, rev, n, a, tries, sentence(err))
		return
	}
	d.Old.Routes[n].Dark = c.Routes[n].Dark
	old, now := d.Old.Routes[n], d.New.Routes[n]
	was := old.Automation()
	dark := now.WantsDark() && !old.WantsDark()
	if open := asked(d.New, n, v.recs); dark && len(open) > 0 {
		s.automation(v, http.StatusUnprocessableEntity, c, rev, n, a, tries, "Dark cannot be turned on, because a condition is open. Nothing was saved.")
		return
	}
	onOff := func(b bool) string { return map[bool]string{true: "on", false: "off"}[b] }
	again := func(a config.Automation) string {
		switch {
		case a.Recover == nil:
			return number(d.New.Limit("repair_rounds")) + ", the default"
		case *a.Recover == 0:
			return "off"
		}
		return strconv.Itoa(*a.Recover)
	}
	rows := differences(diff{"Dark", onOff(was.Mode != ""), onOff(a.Mode != "")}, diff{"Auto mode", onOff(was.Auto), onOff(a.Auto)}, diff{"Tries after a failure", again(was), again(a)},
		diff{"Solve merge conflicts", onOff(was.Conflicts), onOff(a.Conflicts)}, diff{"Repair the main branch", onOff(was.Repair), onOff(a.Repair)}, diff{"Who merges", merging[was.Merge], merging[a.Merge]},
		diff{"Close the ticket after the merge", onOff(was.Close), onOff(a.Close)})
	// A class that a merge gave back to a person stays there until an admin chooses it again, and to choose what the
	// settings say already is such a choice. So the row of the page shows a person until then.
	var chosenAgain []string
	state := autonomy.Replay(v.recs, false)
	for _, class := range c.Guarded() {
		name := func(a config.Automation) string {
			if a.Who[class] == config.SecondReview {
				return "a second review"
			}
			return "a person"
		}
		before := name(was)
		if state.WentBack(d.New, now, class) != nil && a.Who[class] == config.SecondReview {
			before, chosenAgain = "a person, since a merge went wrong", append(chosenAgain, class)
		}
		rows = append(rows, differences(diff{"Who decides about " + className(class), before, name(a)})...)
	}
	more := now.MergesMore(old) || a.Auto && !was.Auto || dark || len(chosenAgain) > 0
	wrong := ""
	if step == "save" && len(rows) > 0 {
		if !more || on("sure") {
			s.save(v, d, map[string]any{"settings": "automation", "project": routeName(now), "was": was, "is": a}, func() error {
				for _, class := range chosenAgain {
					if err := autonomy.ChooseAgain(s.recorder(v), d.New, now, class); err != nil {
						return err
					}
				}
				if dark {
					return s.goDark(v, d.New, n)
				}
				return nil
			})
			return
		}
		wrong = tickFirst
	}
	notes := []string{"A run that is under way works with this from its next job on. A switch that is turned off counts at once for a merge."}
	if more {
		if dark {
			notes = append(notes, "Dark also turns on: "+strings.Join(protections, "; ")+".",
				"When a condition is not met any more, a person merges again. The log says which one and why, and only an admin turns dark on again.",
				"Requests that are open now wait for a person.")
		}
		now.Dark = now.WantsDark() // what it does once it is on
		notes = append(notes, s.alone(v, d.New, now)...)
	} else if was.Auto && !a.Auto {
		notes = append(notes, "The single switches count again as they stand on the page. Requests that are open now wait for what they say.")
	}
	if d.Apart {
		notes = append(notes, apart)
	}
	data := map[string]any{"Rows": rows, "Notes": notes, "Action": "/setup/automation", "Fields": unsure(v), "Same": len(rows) == 0, "Wrong": wrong}
	if more {
		data["Sure"] = "I know that changes reach the main branch of " + strings.Join(now.Project().Repos, ", ") + " without a person."
	}
	status := http.StatusOK
	if wrong != "" {
		status = http.StatusUnprocessableEntity
	}
	s.form(v, status, "confirm", "Save the automation of "+routeName(now), data)
}

// locked says why a merge has turned merging at once off for this project, or "".
func (s *server) locked(v *visit, c *config.Config, n int) string {
	state := autonomy.Replay(v.recs, false)
	if off := state.Locked(c, c.Routes[n]); off != nil {
		return capital(off.Why) + ". A person merges " + state.Until(c, c.Routes[n])
	}
	return ""
}

func (s *server) mergeAgain(v *visit, c *config.Config, n int) {
	if !s.allowed(v, ports.AuthRequest{Action: "configure"}) {
		return
	}
	if s.locked(v, c, n) != "" {
		if err := autonomy.TurnOn(func(action, job string, detail any) error {
			_, err := s.log.Append(v.who.ID, action, job, detail)
			return err
		}, c, c.Routes[n], autonomy.ByAdmin); err != nil {
			s.fail(v.w, err)
			return
		}
	}
	http.Redirect(v.w, v.r, "/setup/automation?n="+strconv.Itoa(n), http.StatusSeeOther)
}

const tickFirst = "Tick the box first: changes will reach the main branch without a person."

// unsure are the fields that the review carries on. The tick is not one of them: it counts for one review.
func unsure(v *visit) []diff {
	return slices.DeleteFunc(carried(v), func(f diff) bool { return f.What == "sure" })
}

// alone says what happens without a person after the change, and what still waits for one.
func (s *server) alone(v *visit, c *config.Config, r config.Route) (notes []string) {
	do := []string{"a ticket becomes a plan, a change and a request"}
	if n := c.Tries(r); n > 0 {
		do = append(do, "a failed step or CI is tried again up to "+count(n, "time", "times"))
	}
	if r.Conflicts() {
		do = append(do, "merge conflicts are solved and every check runs again")
	}
	when := "as soon as everything passes"
	if r.MayMerge() < 2 {
		when = "once a kind of change has earned trust"
	}
	do = append(do, when+", the factory merges into the main branch")
	if r.Closes() {
		do = append(do, "the ticket is closed")
	}
	notes = append(notes, "Without a person: "+strings.Join(do, "; ")+".")
	place := "a change that the factory cannot place, a job"
	if r.Asks(config.Unclassified) {
		place = "a job"
	}
	notes = append(notes, "Always waits for a person: "+guardedWords(c, r)+". So does "+place+" with several requests, and a repo without a CI.")
	var second []string
	for _, class := range r.SecondClasses() {
		if r.Asks(class) {
			second = append(second, className(class))
		}
	}
	if len(second) > 0 {
		notes = append(notes, "No person decides about: "+strings.Join(second, ", ")+". Such a change merges when a second review says yes to each of its places. A review is a model, and it can be wrong.")
	}
	if len(v.policy.PlanApproval) > 0 {
		notes = append(notes, "Plans that the policy file names wait for an approval as before.")
	}
	who := "Whoever can create a ticket there"
	if l := r.From.Labels; len(l) > 0 {
		who = "Whoever may set the label " + l[0]
	}
	notes = append(notes, who+" starts work that can reach the main branch.")
	if warn := unlimited(c); warn != "" {
		notes = append(notes, warn)
	}
	if control.Watching(s.env.Data) == nil {
		notes = append(notes, "Nothing keeps the factory running now. Start proofmill run --watch on this machine, or press Start for one round at a time.")
	}
	return notes
}

// stop ends the work. It asks only the role and no gate of a company, because a program that hangs must
// not keep anybody from stopping.
func (s *server) stop(v *visit) {
	d := v.policy.Authorize(ports.AuthRequest{Actor: v.who.ID, Role: v.who.Role, Action: "cancel"})
	if !d.Allow {
		if _, err := s.log.Append(v.who.ID, "panel.cancel", "", d); err != nil {
			s.fail(v.w, err)
			return
		}
		s.say(v.w, http.StatusForbidden, "Not allowed: "+clean(d.Reason)+".")
		return
	}
	if err := control.Halt(s.log, s.env.Data, v.who.ID, v.r.PostFormValue("now") != ""); err != nil {
		s.fail(v.w, err)
		return
	}
	http.Redirect(v.w, v.r, "/", http.StatusSeeOther)
}

// automationWords is one line about all switches.
func automationWords(a config.Automation) string {
	words := []string{"merged by " + merging[a.Merge]}
	if a.Auto {
		words = append([]string{"auto mode"}, words...)
	}
	if a.Mode != "" {
		words = append([]string{a.Mode}, words...)
	}
	if a.Recover != nil {
		words = append(words, count(*a.Recover, "try", "tries"))
	}
	if a.Conflicts {
		words = append(words, "conflicts solved")
	}
	if !a.Close {
		words = append(words, "tickets stay open")
	}
	if len(a.Who) > 0 {
		words = append(words, "a second review decides about "+strings.Join(slices.Sorted(maps.Keys(a.Who)), " and "))
	}
	return strings.Join(words, ", ")
}
