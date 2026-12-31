package results

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// Often is how many different jobs one cause has to hit within Watched before it counts as one that comes back.
const Often = 3

// Recurring is a cause that stopped or repeated several jobs of one project. It holds fixed words of the
// factory and the names of the jobs, and no text of a log, a ticket or a check. Only the cause of a check that fails
// without a change also has the name of the check and of its failed tests, in harmless characters.
type Recurring struct {
	Cause string // its name, which stays the same
	Text  string
	Jobs  []Struck
	Check string   // the one that fails without a change; empty for every other cause
	Tests []string // that failed in it, at most mostTests
	More  int      // how many tests are left out
}

// Struck is a job that the cause hit, with the step where it did so last.
type Struck struct{ Key, Step string }

// Recur returns the causes that came back in a project, the one with the most jobs first. A run counts also
// when a later one of the same job succeeded, and each job counts once. Jobs for which skip is true never count.
// after says for a cause from when on it counts, such as the last ticket about it.
//
// No work on code repairs what has no known cause, used up a limit or was the word of a person. The same holds for
// a run that ended with the factory, or because nobody wants its ticket any more. A repair that the writer is
// asked for after a check, the CI or a merge conflict is the normal way of a job.
//
// A check that fails without a change stops no job, but nothing merges alone. For it OftenBroken jobs are enough.
func Recur(recs []audit.Record, c *config.Config, name string, now time.Time, skip func(job string) bool, after map[string]time.Time) []Recurring {
	type hit struct{ cause, step string }
	jobs, hits, texts := map[string]*Job{}, map[string][]hit{}, map[string]string{}
	var keys []string
	for _, r := range recs {
		if r.Job == "" || strings.Contains(r.Job, ":") || skip(r.Job) {
			continue
		}
		j := jobs[r.Job]
		if j == nil {
			j = &Job{Key: r.Job, state: "running", at: atStart, seen: map[string]followed{}, outcomes: map[string]bool{}, kept: map[string]bool{},
				merging: map[string]string{}, ours: map[string]bool{}, looked: map[string]bool{}}
			jobs[r.Job] = j
			keys = append(keys, r.Job)
		}
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		before := j.at
		j.take(r, at)
		if now.Sub(at) > Watched {
			continue
		}
		struck := j
		switch r.Action {
		case "job.failed", "job.refused":
			if Withdrawn(j.reason) {
				continue
			}
		case "recover":
			var d struct{ Step, Cause, Repo string }
			json.Unmarshal(r.Detail, &d) // what does not fit stays empty
			if d.Repo != "" {
				continue
			}
			struck = &Job{state: "failed", reason: d.Cause, at: cmp.Or(station(d.Step), before)}
		default:
			continue
		}
		cause, words := struck.cause()
		if cause == "ended" || slices.Contains([]string{NoCause, Limit, Person}, words.Group) || !at.After(after[cause]) {
			continue
		}
		texts[cause] = words.Text
		hits[r.Job] = append(hits[r.Job], hit{cause, struck.at})
	}
	found := map[string]*Recurring{}
	for _, key := range keys {
		if len(hits[key]) == 0 || project(c, jobs[key]) != name {
			continue
		}
		last := map[string]string{}
		for _, h := range hits[key] {
			last[h.cause] = h.step
		}
		for cause, step := range last {
			if found[cause] == nil {
				found[cause] = &Recurring{Cause: cause, Text: texts[cause]}
			}
			found[cause].Jobs = append(found[cause].Jobs, Struck{key, step})
		}
	}
	var out []Recurring
	for _, f := range found {
		if len(f.Jobs) >= Often {
			out = append(out, *f)
		}
	}
	out = append(out, brokenCauses(recs, c, name, now, skip, after)...)
	slices.SortFunc(out, func(a, b Recurring) int {
		return cmp.Or(cmp.Compare(len(b.Jobs), len(a.Jobs)), cmp.Compare(a.Cause, b.Cause))
	})
	return out
}
