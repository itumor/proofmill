package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// OftenBroken is how many finished jobs in a row a check has to fail in without their change before a person hears of it.
const OftenBroken = 2

// mostTests is how many failed tests a cause names, and longestName how long each name may be.
const (
	mostTests   = 10
	longestName = 100
)

// FailedBefore is a check that was skipped because it fails without the change too. The record "round" lists them
// under failed_before.
type FailedBefore struct {
	Check string `json:"check"`
	Tests string `json:"tests,omitempty"` // the names of the failed tests, one in each line: text of untrusted code
}

// Broken is a check of a project that failed without a change in each of the last jobs that say something about it.
type Broken struct {
	Project, Check string
	Since          time.Time // the first of these jobs

	hits []brokenHit // the oldest first
}

type brokenHit struct {
	job, tests string
	at         time.Time
}

func (b Broken) String() string {
	return fmt.Sprintf("%s: the check %s fails without a change since %s. Nothing merges alone until it passes.",
		b.Project, harmless(b.Check), b.Since.UTC().Format("2006-01-02 15:04 UTC"))
}

// BrokenBefore returns these checks, sorted by project and name. Only a finished job counts, once and with what it
// said last. A job in which the check passed ends the row. One in which it did not run, failed because of the change
// or was skipped for another reason says nothing. Each repo of a project has a row of its own.
func BrokenBefore(recs []audit.Record, c *config.Config) []Broken {
	type check struct{ repo, name string }
	type verdict struct {
		brokenHit
		broken bool
	}
	type row struct {
		check
		verdict
	}
	jobs, open := map[string]*Job{}, map[string]map[check]verdict{}
	var rows []row // of finished jobs, in the order in which they finished
	for _, r := range recs {
		if r.Job == "" || strings.Contains(r.Job, ":") {
			continue
		}
		j := jobs[r.Job]
		if j == nil {
			j = &Job{Key: r.Job}
			jobs[r.Job], open[r.Job] = j, map[check]verdict{}
		}
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		switch r.Action {
		case "plan":
			j.take(r, at) // for its repos
		case "round":
			var d struct {
				Repo     string
				Evidence []struct{ Name, Result string }
				Before   []FailedBefore `json:"failed_before"`
			}
			json.Unmarshal(r.Detail, &d) // what does not fit stays empty
			for _, e := range d.Evidence {
				if e.Result == "passed" {
					open[r.Job][check{d.Repo, e.Name}] = verdict{brokenHit{job: r.Job, at: at}, false}
				}
			}
			for _, b := range d.Before {
				open[r.Job][check{d.Repo, b.Check}] = verdict{brokenHit{r.Job, b.Tests, at}, true}
			}
		case "job.opened", "job.exists", "job.checked", "job.refused", "job.failed":
			for k, v := range open[r.Job] {
				rows = slices.DeleteFunc(rows, func(o row) bool { return o.check == k && o.job == r.Job })
				rows = append(rows, row{k, v})
			}
			clear(open[r.Job])
		}
	}

	type place struct {
		project string
		check
	}
	streaks := map[place][]brokenHit{}
	for _, r := range rows {
		k := place{project(c, jobs[r.job]), r.check}
		if !r.broken {
			delete(streaks, k)
		} else {
			streaks[k] = append(streaks[k], r.brokenHit)
		}
	}
	var out []Broken
	for k, hits := range streaks {
		if len(hits) < OftenBroken || k.project == Unknown {
			continue
		}
		i := slices.IndexFunc(out, func(b Broken) bool { return b.Project == k.project && b.Check == k.name })
		if i < 0 {
			i = len(out)
			out = append(out, Broken{Project: k.project, Check: k.name})
		}
		out[i].hits = append(out[i].hits, hits...)
	}
	for i := range out {
		slices.SortFunc(out[i].hits, func(a, b brokenHit) int {
			if n := a.at.Compare(b.at); n != 0 {
				return n
			}
			return strings.Compare(a.job, b.job)
		})
		out[i].Since = out[i].hits[0].at
	}
	slices.SortFunc(out, func(a, b Broken) int {
		if n := strings.Compare(a.Project, b.Project); n != 0 {
			return n
		}
		return strings.Compare(a.Check, b.Check)
	})
	return out
}

// brokenCauses gives these checks of one project to Recur, with the same meaning of skip and after.
func brokenCauses(recs []audit.Record, c *config.Config, name string, now time.Time, skip func(job string) bool, after map[string]time.Time) (out []Recurring) {
	for _, b := range BrokenBefore(recs, c) {
		if b.Project != name {
			continue
		}
		check := harmless(b.Check)
		r := Recurring{Cause: "fails without a change: " + check, Text: "the check " + check + " already fails without a change", Check: check}
		if slices.ContainsFunc(out, func(o Recurring) bool { return o.Cause == r.Cause }) {
			continue // two names that differ only in other characters share a ticket
		}
		var tests []string
		for _, h := range b.hits {
			if skip(h.job) || now.Sub(h.at) > Watched || !h.at.After(after[r.Cause]) {
				continue
			}
			if s := (Struck{h.job, atChecks}); !slices.Contains(r.Jobs, s) {
				r.Jobs = append(r.Jobs, s)
			}
			for _, t := range strings.Split(h.tests, "\n") {
				if t = harmless(t); t != "" && !slices.Contains(tests, t) {
					tests = append(tests, t)
				}
			}
		}
		if len(r.Jobs) < OftenBroken {
			continue
		}
		r.Tests = tests[:min(len(tests), mostTests)]
		r.More = len(tests) - len(r.Tests)
		out = append(out, r)
	}
	return out
}

// harmless makes a name of untrusted code safe for a ticket and a terminal: in one short line, and without
// characters that make a link, a mention, code or other markup.
func harmless(s string) string {
	s = strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.ContainsRune(" _-./:=+,", c):
			return c
		}
		return '?'
	}, strings.Join(strings.Fields(s), " "))
	for strings.Contains(s, "//") { // no address
		s = strings.ReplaceAll(s, "//", "/")
	}
	return strings.TrimSpace(s[:min(len(s), longestName)])
}
