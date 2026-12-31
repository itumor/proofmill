package results

import (
	"regexp"
	"strings"
)

// The groups of causes, in the order in which they are shown.
const (
	Change  = "the change was not good enough"
	Trouble = "the factory had trouble"
	Limit   = "a limit was reached"
	Person  = "a person or a rule said no"
	NoCause = "the cause is not known"
)

var Groups = []string{Trouble, Limit, Change, Person, NoCause}

// Cause says in plain words why a job stopped, and what to do next.
type Cause struct {
	Group string `json:"group"`
	Text  string `json:"text"`
	Next  string `json:"next"`
}

const again = " Then start the ticket again."

var causes = map[string]*Cause{
	"memory":     {Trouble, "the system killed the worker or a check, which happens when memory runs out", "Give it more memory under Setup, Limits, or run fewer jobs at the same time." + again},
	"time":       {Trouble, "a step took longer than it may", "Allow more minutes under Setup, Limits, or make the ticket smaller." + again},
	"silent":     {Trouble, "the worker ended without an answer, so the most it could have cost was booked", "Look at the memory and the time of a worker under Setup, Limits." + again},
	"model":      {Trouble, "the model gave no answer", "Look at the status page and the account of the provider." + again},
	"server":     {Trouble, "a server gave no answer", "Look whether the forge, the tracker and the network work." + again},
	"login":      {Trouble, "a login or a token was refused", "Run proofmill doctor, and renew the token that it names." + again},
	"missing":    {Trouble, "a repo, a branch or a ticket was not found", "Compare the names under Setup with the forge." + again},
	"sandbox":    {Trouble, "the sandbox did not start", "Run proofmill doctor, which looks at Docker and the images." + again},
	"worker":     {Trouble, "the worker ended with an error", "Read the reason on the page of the job." + again},
	"program":    {Trouble, "a program of your own failed", "Read the reason on the page of the job, and repair the program." + again},
	"unread":     {Trouble, "the checks of the request could not be read", "Look at the request. The next run asks again."},
	"half":       {Trouble, "only some of the requests exist", "Look at the requests of this ticket, and close or finish them."},
	"ended":      {Trouble, "the run was ended before the job was done, so the next run goes on with it", "Nothing, while the factory keeps running. Otherwise start a run."},
	"cut off":    {Trouble, "the log ends in the middle of the job, so the next run goes on with it", "Nothing, while the factory keeps running. Otherwise start a run."},
	"run money":  {Limit, "the money for one job was used up", "Raise the limit for one job under Setup, Limits, or make the ticket smaller." + again},
	"day money":  {Limit, "the money for the day was used up", "Start a run tomorrow (the day ends at 00:00 UTC), or raise the limit of the day under Setup, Limits."},
	"no price":   {Limit, "a model has no price, so the money cannot be counted", "Choose a model with a price, or set the limits on money to none." + again},
	"ci":         {Change, "the checks of the request stayed red", "Read the request, and repair or close it."},
	"review":     {Change, "the review said no", "Read what it found on the page of the job, and make the ticket clearer." + again},
	"check":      {Change, "a check did not pass", "Read the output on the page of the job, and make the ticket clearer." + again},
	"nothing":    {Change, "the writer changed nothing", "Say in the ticket what has to be different." + again},
	"outside":    {Change, "the change touched files outside the plan", "Name the files in the ticket." + again},
	"class":      {Change, "the change was riskier than its plan", "Say in the ticket which files may change, or split it." + again},
	"size":       {Change, "the change was too big", "Split the ticket into smaller ones."},
	"refused":    {Change, "the change was not accepted", "Read the reason on the page of the job, and make the ticket clearer." + again},
	"plan":       {Change, "the plan could not be used", "Say in the ticket what to change and how to check it." + again},
	"rejected":   {Person, "a person rejected the plan", "Read why, and change the ticket." + again},
	"policy":     {Person, "a rule of the policy said no", "Read the reason. Change the ticket, or ask an admin about the policy."},
	"secret":     {Person, "the ticket or the change holds a secret", "Look where the secret comes from, and take it out." + again},
	"route":      {Person, "the repo is not in the project any more", "Put the repo back into the project, or take the label from the ticket."},
	"somebody":   {Person, "somebody else changed the request or its branch", "Look at the request, and finish or close it."},
	"not known":  {NoCause, "the log does not say a cause that the factory knows", "Read the reason and the records on the page of the job."},
	"not told":   {NoCause, "the log holds no reason", "Read the records on the page of the job."},
	"held money": {Limit, "the money was used up by new tries after a failure", "Read on the page of the job what failed first." + again},
}

// stalled is the cause of a worker that limits.worker_quiet_minutes stopped.
var stalled = &Cause{Trouble, "the worker stalled: it printed nothing for longer than it may", "Read the last steps on the page of the job. If the worker only works without a word, allow more quiet minutes under Setup, Limits." + again}

// wordless is the reason of such a job. The money may stand before it, and the model or the tries behind it.
var wordless = regexp.MustCompile(`(^|[;:]\s)the worker printed nothing for \d+ (minutes|seconds)\b`)

// repeat is the cause of a job that repeat_stop ended. The reason goes on with what refused the patch.
var repeat = &Cause{Change, "the writer made the same refused change again, so the job stopped early", "Read on the page of the job why the change was refused, and make the ticket clearer." + again}

var twice = regexp.MustCompile(`^repeat_stop: `)

// noPlan is the cause of a job whose planner said that no change in the repos can solve the ticket. The
// planner gives the reason in its own words, so this rule comes before those that look for words.
var noPlan = &Cause{Change, "no plan is possible for the ticket", "Read the reason on the page of the job. Correct the ticket, or add the repo that it needs to the project." + again}

// planless fits its reason. The limit that the planner reached with this answer may stand before it.
var planless = regexp.MustCompile(`^(stopped: [^;]*; )?refused: no plan is possible: `)

// projectMoney is the cause of a job whose project reached limits.usd_per_project_day.
var projectMoney = &Cause{Limit, "the money of this project for the day was used up", "Start a run tomorrow (the day ends at 00:00 UTC), or raise the limit of a project for each day under Setup, Limits."}

var ofProject = regexp.MustCompile(`\(usd_per_project_day\)`)

// rules are asked in this order, and the first one that fits counts. The worker and the forge come
// before the money, because a worker that dies costs money too.
var rules = []struct {
	cause string
	fits  *regexp.Regexp
}{
	{"repeat", twice},
	{"no plan", planless},
	{"rejected", regexp.MustCompile(`^the plan was rejected by `)},
	{"secret", regexp.MustCompile(`^refused: (a file name|the patch|the ticket or plan) (contains|adds) a `)},
	{"memory", regexp.MustCompile(`^refused: check ".*" failed with exit code 137\b`)},
	{"review", regexp.MustCompile(`^refused: check "(review|.*: review)" failed with |^refused: check ".*" failed with .*\bverdict reject`)},
	{"check", regexp.MustCompile(`^refused: check "`)}, // the rest of the text is the output of a check
	{"nothing", regexp.MustCompile(`^refused: the worker changed nothing`)},
	{"outside", regexp.MustCompile(`^refused: ".*" is outside the plan`)},
	{"class", regexp.MustCompile(`^refused: the change belongs to class `)},
	{"size", regexp.MustCompile(`^refused: (the patch has \d+ bytes|\d+ files changed), the limit is `)},
	{"route", regexp.MustCompile(`is not in the route any more`)},
	{"somebody", regexp.MustCompile(`somebody else changed or closed the request|\[rejected\]`)},
	{"ci", regexp.MustCompile(`^the CI of .* fails, and no repair round is left`)},
	{"half", regexp.MustCompile(`requests exist already, so a person has to look`)},

	{"stalled", wordless},
	{"memory", regexp.MustCompile(`(?i)exit code 137\b|OOMKilled|out of memory|cannot allocate memory`)},
	{"time", regexp.MustCompile(`stopped after \d+ seconds|did not end within|DeadlineExceeded`)},
	{"run money", regexp.MustCompile(`reached its spending limit|would pass its limit`)},
	{"login", regexp.MustCompile(`(?i)\b40[13] (unauthorized|forbidden)|(answered with status|returned error:) 40[13]\b|authentication failed|could not read (username|password)|the token may not |needs a key|refused the key|secret \S+ is empty`)},
	{"model", regexp.MustCompile(`last call to the model failed|the model server `)},
	{"no price", regexp.MustCompile(`a model call has no price`)},
	{"day money", regexp.MustCompile(`\(usd_per_day\)`)},
	{"project money", ofProject},
	{"run money", regexp.MustCompile(`\(usd_per_run\)`)},
	{"sandbox", regexp.MustCompile(`(?i)sandbox did not start|so no sandbox|proxy did not start|not on this machine|no such image|exit code 12[67]\b|^docker |pod \S+ (cannot|did not) start|does not enforce network policies|(proxy of|connection to) the sandbox|needs an image`)},
	{"program", regexp.MustCompile(`^provider |the external `)},
	{"unread", regexp.MustCompile(`but its CI cannot be read`)},
	{"server", regexp.MustCompile(`(?i)connection (refused|reset)|no such host|timeout|\bEOF\b|deadline exceeded|\b(429|50[0234]) |returned error: 5\d\d|could ?n.t resolve|cannot resolve|could not resolve|rate limit|too many requests`)},
	{"missing", regexp.MustCompile(`(?i)the forge has no repo|not found\b|^no ticket `)},
	{"ended", regexp.MustCompile(`context canceled|the run was cancelled|signal: |signal received`)},
	{"worker", regexp.MustCompile(`^the (worker|planner|reviewer) ended with exit code |^worker returned `)},
}

func match(reason string) *Cause {
	for _, r := range rules {
		if r.fits.MatchString(reason) {
			if r.fits == wordless {
				return stalled
			}
			if r.fits == twice {
				return repeat
			}
			if r.fits == planless {
				return noPlan
			}
			if r.fits == ofProject {
				return projectMoney
			}
			return causes[r.cause]
		}
	}
	return nil
}

// joint fits a check that ran with all repos of a plan together. Its name begins with its repo.
var joint = regexp.MustCompile(`^refused: check "plan of ([^\s"\\]+): `)

// ofRepo names the repo whose check stopped a job that changes several repos. The name of a check is
// free text, so only the memory is asked for as another cause.
func ofRepo(reason string) *Cause {
	m := joint.FindStringSubmatch(reason)
	if m == nil {
		return nil
	}
	c := *causes["check"]
	c.Text = "a check of " + m[1] + " did not pass"
	if match(reason) == causes["memory"] {
		c = *causes["memory"]
		c.Text += " (a check of " + m[1] + ")"
	}
	return &c
}

// why finds the cause of a job that stopped. What the log does not say stays unknown.
func (j *Job) why() *Cause {
	if c := ofRepo(j.reason); c != nil {
		return c
	}
	c := match(j.reason)
	if c == causes["run money"] { // the money may only be what a failure cost
		if j.only() {
			if strings.Contains(j.reason, "the worker ended with exit code ") {
				return causes["worker"]
			}
			return causes["silent"]
		}
		if t := match(j.tried); j.tried != "" && t != nil && t.Group == Trouble {
			return causes["held money"]
		}
	}
	switch {
	case c != nil:
		return c
	case j.reason == "":
		return causes["not told"]
	case j.at == atPlan: // the planner answers in its own words
		return causes["plan"]
	case j.state == "refused" && (j.at == atStart || j.at == atApproval):
		return causes["policy"]
	case j.state == "refused" && (j.at == atBuild || j.at == atChecks):
		return causes["refused"]
	}
	return causes["not known"]
}

// named finds the name of a cause, which stays the same when its words change. It holds no text of a log.
func named(c *Cause) string {
	switch c {
	case stalled:
		return "stalled"
	case repeat:
		return "repeat"
	case noPlan:
		return "no plan"
	case projectMoney:
		return "project money"
	case wrongLabel:
		return "after label"
	}
	for name, known := range causes {
		if c == known {
			return name
		}
	}
	return "not known"
}

// cause is why with a name, and only with the fixed words: what ofRepo adds is left out.
func (j *Job) cause() (string, *Cause) {
	c := j.why()
	switch {
	case j.label:
		c = wrongLabel
	case joint.MatchString(j.reason):
		if c = causes["check"]; match(j.reason) == causes["memory"] {
			c = causes["memory"]
		}
	}
	return named(c), c
}
