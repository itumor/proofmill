package results

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

func init() { autonomy.OpenConditions = open }

// The shares, in percent, that the tickets of the last darkDays must reach before a project counts as ready
// to run without people.
const (
	darkDays      = 30
	darkFirstTry  = 80
	darkChecked   = 95
	darkStillGood = 95
)

// answer says whether a condition is met. The zero value is not known, which never counts as met.
type answer int

const (
	notKnown answer = iota
	notMet
	met
)

func (a answer) String() string {
	return map[answer]string{notKnown: "not known", notMet: "not met", met: "met"}[a]
}

// condition is one line of the check.
type condition struct {
	Name   string
	Answer answer
	Found  string // what the settings or the log say
	Next   string // what a person can do, when it is not met
}

func (c condition) String() string {
	s := fmt.Sprintf("%-9s  %s: %s.", c.Answer, c.Name, c.Found)
	if c.Answer != met {
		s += " " + c.Next
	}
	return Plain(s) // names of models and repos are text of others
}

func dark(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("dark", flag.ContinueOnError)
	words, err := command.Parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) != 2 || words[0] != "check" || words[1] == "" {
		return errors.New("usage: dark check <project>")
	}
	var known []string
	for _, r := range e.Config.Routes {
		known = append(known, Name(r))
	}
	i := slices.IndexFunc(known, func(n string) bool { return strings.EqualFold(n, words[1]) })
	if i < 0 {
		return fmt.Errorf("there is no project %q, only: %s", words[1], strings.Join(known, "; "))
	}
	recs, err := records(e.Data)
	if err != nil {
		return err
	}
	return tell(os.Stdout, known[i], ready(recs, e.Config, time.Now(), known[i]))
}

// open is what a project with mode: dark asks before it runs without people: every condition that is not met,
// with what the log or the settings say. A condition that is not known is open too.
func open(c *config.Config, i int, recs []audit.Record, now time.Time) (out []string) {
	project := Name(c.Routes[i])
	for n, r := range c.Routes {
		if n != i && strings.EqualFold(Name(r), project) { // the log knows a project by its name
			return []string{Plain(fmt.Sprintf("Two projects are called %q, so nobody can tell their numbers apart. Give one of them another name.", project))}
		}
	}
	for _, c := range ready(recs, c, now, project) {
		if c.Answer != met {
			out = append(out, Plain(fmt.Sprintf("%s: %s. %s", c.Name, c.Found, c.Next)))
		}
	}
	return out
}

// tell prints the conditions. It returns an error unless all of them are met.
func tell(w io.Writer, project string, all []condition) error {
	n := map[answer]int{}
	for _, c := range all {
		n[c.Answer]++
		if _, err := fmt.Fprintln(w, c); err != nil {
			return err
		}
	}
	if n[met] < len(all) {
		return fmt.Errorf("%s is not ready to run without people: of %d conditions, %d not met and %d not known", Plain(project), len(all), n[notMet], n[notKnown])
	}
	return nil
}

// ready judges every condition for a project from the settings and the audit log alone.
func ready(recs []audit.Record, c *config.Config, now time.Time, project string) []condition {
	jobs := Of(recs, c, now)
	r := Sum(jobs, now, darkDays, project)
	old := "merged at least 7 days ago"
	return []condition{
		mainCI(recs, jobs, c, project),
		otherReviewer(c),
		moneyLimits(c),
		afterMerge(c),
		scenariosOn(c, project),
		share("a request at the first try", r.Alone.FirstTry, darkFirstTry, r.Merged, "merged",
			"Read in `proofmill results` why tickets stopped or needed a repair."),
		share("checked after the merge", r.Alone.Checked, darkChecked, r.Merged, "merged",
			"Read in `proofmill results --json` why nobody checked the target branch after a merge."),
		share("still good 7 days after the merge", r.Alone.StillGood, darkStillGood, min(r.Merged, r.Alone.StillGood.Of), old,
			"Read in `proofmill results --json` what broke, was reverted or was not checked, and add the check that was missing."),
	}
}

// share compares a part with a target in percent. With fewer than Few tickets that count, it says nothing.
func share(name string, p Part, target, tickets int, which, next string) condition {
	c := condition{Name: name, Next: next}
	if tickets < Few {
		c.Found = fmt.Sprintf("only %s %s in the last %d days, and %d are needed", plural(tickets, "ticket"), which, darkDays, Few)
		c.Next = "Let the project work with a person until there are enough."
		return c
	}
	c.Found = fmt.Sprintf("%d of %d (%.2f %%), and the target is %d %%", p.N, p.Of, 100*float64(p.N)/float64(p.Of), target)
	if c.Answer = notMet; 100*p.N >= target*p.Of {
		c.Answer = met
	}
	return c
}

// mainCI says whether every repo of the project has a CI on its main branch. The settings do not say it, so
// only what the log saw after a merge of this project counts, and of that the newest record for each repo.
func mainCI(recs []audit.Record, jobs []*Job, c *config.Config, project string) condition {
	ours := map[string]bool{}
	for _, j := range jobs {
		ours[j.Key] = strings.EqualFold(j.Project, project)
	}
	saw := map[string]answer{}
	for _, r := range recs {
		if !ours[r.Job] {
			continue
		}
		if repo, a := evidence(r); a != notKnown {
			saw[strings.ToLower(repo)] = a
		}
	}
	var none, open []string
	for _, r := range c.Routes {
		if !strings.EqualFold(Name(r), project) {
			continue
		}
		for _, repo := range r.To.Repos {
			switch saw[strings.ToLower(repo)] {
			case notMet:
				none = append(none, repo)
			case notKnown:
				open = append(open, repo)
			}
		}
	}
	out := condition{Name: "a CI on the main branch"}
	switch {
	case len(none) > 0:
		out.Answer, out.Found = notMet, "no check finished after the last merge in "+strings.Join(none, ", ")
		out.Next = "Let the CI of the repo run on each push to the main branch."
	case len(open) > 0:
		out.Found = "the log has no finished check after a merge in " + strings.Join(open, ", ")
		out.Next = "Merge a request of the factory there, and let `proofmill run` look at the checks after it."
	default:
		out.Answer, out.Found = met, "checks finished after the last merge in every repo"
	}
	return out
}

// evidence returns what a record says about the CI on the main branch of a repo: met when checks finished
// there, notMet when none did, and notKnown when it says nothing about that.
func evidence(r audit.Record) (repo string, a answer) {
	var d struct {
		Repo, CI, Reason string
		Signals          []struct {
			Kind, Detail string
			OK           bool
		}
	}
	if json.Unmarshal(r.Detail, &d) != nil {
		return "", notKnown
	}
	switch r.Action {
	case "autonomy.main":
		switch d.CI {
		case "passed", "failed":
			return d.Repo, met
		case "none":
			return d.Repo, notMet
		}
	case "after.healthy", "after.broken", "after.unclear":
		if len(d.Signals) == 0 { // it comes from the checks of the merged commit
			return d.Repo, met
		}
		for _, s := range d.Signals { // the others, such as an address that answers, are no CI
			if s.Kind == "pipeline" && (s.OK || strings.Contains(s.Detail, ": failed ")) {
				return d.Repo, met
			}
		}
	case "after.unchecked": // it has other reasons too, such as a forge that cannot tell
		if strings.HasPrefix(d.Reason, "no check finished") || strings.HasPrefix(d.Reason, "the checks of the merged commit did not finish") {
			return d.Repo, notMet
		}
	}
	return "", notKnown
}

// otherReviewer says whether the reviewer shares no model with anybody who writes. The same name at another
// provider is the same model.
func otherReviewer(c *config.Config) condition {
	out := condition{Name: "a reviewer with another model than the writer", Next: "Give the role that reviews a model that no writer uses, and turn on `review_agent`."}
	f := c.Feature("review_agent")
	if !f.On {
		out.Answer, out.Found = notMet, "the feature review_agent is off"
		return out
	}
	if !slices.Contains(f.Names(), "builtin") {
		out.Found = "a program of your own reviews, and the settings do not say with which model"
		out.Next = "Use the provider `builtin` for `review_agent`, or make sure of it yourself."
		return out
	}
	role, _ := f.Settings["model"].(string)
	role = cmp.Or(role, "reviewer")
	if len(c.Chain(role)) == 0 {
		out.Answer, out.Found = notMet, "no model has the role "+role
		return out
	}
	writers := append([]string{"writer"}, slices.Collect(maps.Values(c.Labels()))...)
	for _, name := range c.Profiles() {
		writer, err := c.ProfileRole(name)
		if err != nil {
			out.Found = err.Error()
			out.Next = "Correct the profile in `model_choice.profiles`."
			return out
		}
		writers = append(writers, writer)
	}
	slices.Sort(writers)
	writers = slices.Compact(writers)
	for _, writer := range writers {
		for _, name := range c.Chain(writer) {
			if slices.ContainsFunc(c.Chain(role), func(n string) bool { return strings.EqualFold(n, name) }) {
				out.Answer, out.Found = notMet, fmt.Sprintf("%s and %s share the model %s", role, writer, name)
				return out
			}
		}
	}
	for _, r := range append([]string{role}, writers...) {
		switch {
		case len(c.Chain(r)) == 0:
			out.Found, out.Next = "no model has the role "+r, "Name one for it in `models`."
			return out
		case c.Way(r) != "builtin":
			out.Found = fmt.Sprintf("%s chooses the model of %s, and the settings do not say which one", c.Way(r), r)
			out.Next = "Use the provider `builtin` for `model_choice`, or make sure of it yourself."
			return out
		}
	}
	out.Answer, out.Found = met, fmt.Sprintf("%s has %s, which no writer uses", role, strings.Join(c.Chain(role), ", "))
	return out
}

// moneyLimits counts the defaults too, because they hold when the file names no limit.
func moneyLimits(c *config.Config) condition {
	out := condition{Name: "both limits of money", Answer: met}
	var found, none []string
	for _, name := range []string{"usd_per_run", "usd_per_day"} {
		usd := c.Limit(name)
		if math.IsInf(usd, 1) {
			none = append(none, name)
			found = append(found, name+" is none")
			continue
		}
		found = append(found, fmt.Sprintf("%s is %.2f", name, usd))
	}
	out.Found = strings.Join(found, " and ")
	if len(none) > 0 {
		out.Answer, out.Next = notMet, "Set "+strings.Join(none, " and ")+" in `limits` to an amount."
	}
	return out
}

func afterMerge(c *config.Config) condition {
	if c.Feature("after_merge").On {
		return condition{Name: "after_merge", Answer: met, Found: "it is on"}
	}
	return condition{Name: "after_merge", Answer: notMet, Found: "it is off", Next: "Set `features.after_merge.on: true`."}
}

// scenariosOn asks for the project, because mode: dark turns the scenarios on for its own jobs.
func scenariosOn(c *config.Config, project string) condition {
	off := func(r config.Route) bool {
		f := c.FeatureOf("tests", r)
		on, _ := f.Settings["scenarios"].(bool)
		return strings.EqualFold(Name(r), project) && !(on && f.On)
	}
	if !slices.ContainsFunc(c.Routes, off) {
		return condition{Name: "scenarios", Answer: met, Found: "they are on"}
	}
	return condition{Name: "scenarios", Answer: notMet, Found: "they are off", Next: "Set `on: true` and `scenarios: true` in `features.tests`."}
}
