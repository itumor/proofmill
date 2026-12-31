package order

import (
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// Past says what the order would have done for the merge conflicts of the log.
type Past struct {
	Planned   int // tickets with a plan
	Tickets   int // that met a conflict
	Apart     int // of them, those that would have met none
	Conflicts int
	Avoided   int
	Lines     []string // one for each ticket and answer
}

// Look compares each ticket that met a conflict with those that were merged while it was under way.
func Look(recs []audit.Record, c *config.Config, now time.Time) (*Past, error) {
	ts, err := read(recs, c, now)
	if err != nil {
		return nil, err
	}
	p := &Past{}
	for _, t := range ts.all {
		if len(t.areas) > 0 {
			p.Planned++
		}
		if len(t.conflicts) == 0 {
			continue
		}
		p.Tickets++
		avoided := 0
		for _, x := range t.conflicts {
			ok, why := ts.judge(t, x)
			if ok {
				avoided++
			}
			if line := t.key + ": " + why; !slices.Contains(p.Lines, line) {
				p.Lines = append(p.Lines, line)
			}
		}
		p.Conflicts += len(t.conflicts)
		if p.Avoided += avoided; avoided == len(t.conflicts) {
			p.Apart++
		}
	}
	return p, nil
}

// judge says whether the order would have avoided a conflict. In doubt it would not: every file with the
// conflict needs a merged ticket that explains it, and all of those must have a relation with t.
func (ts *tickets) judge(t *ticket, x conflict) (bool, string) {
	var places []string
	for _, f := range x.files {
		places = append(places, x.repo+":"+f)
	}
	known := len(places) > 0
	if !known { // git solved it alone, so any file of the plan can be the one
		for _, a := range t.areas {
			if repo, _, _ := strings.Cut(a, ":"); strings.EqualFold(repo, x.repo) {
				places = append(places, a)
			}
		}
	}
	var kept []string
	for _, place := range places {
		found := false
		_, file, _ := strings.Cut(place, ":")
		for _, u := range ts.all {
			if u == t || u.state != merged || !u.merged.After(x.from) || u.merged.After(x.at) || !ts.changes(u, place) {
				continue
			}
			found = true
			why := ""
			switch {
			case ts.touch(t.areas, u.areas):
				why = ts.both(t, u) + " (" + Files + ")"
			case ts.reach(t, always)[u] || ts.reach(u, always)[t]:
				why = "an " + afterLabel + " label (" + Person + ")"
			default:
				return false, "not avoided, " + u.key + " changed " + file + " too, and nothing in the two plans keeps them apart"
			}
			if why = u.key + ": " + why; !slices.Contains(kept, why) {
				kept = append(kept, why)
			}
		}
		if known && !found {
			return false, "not known, no merged ticket has " + file + " in its plan"
		}
	}
	if len(kept) == 0 {
		return false, "not known, no ticket that was merged meanwhile has a file of its plan"
	}
	return true, "avoided, one after the other with " + strings.Join(kept, "; ")
}

func always(*ticket) bool { return true }

// changes says whether a file is in the plan of u, also one that holds nobody, such as a changelog.
func (ts *tickets) changes(u *ticket, place string) bool {
	return ts.touch(u.areas, []string{place}) || slices.ContainsFunc(u.areas, func(a string) bool { return strings.EqualFold(a, place) })
}
