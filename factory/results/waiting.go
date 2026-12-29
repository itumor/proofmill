package results

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/itumor/proofmill/factory/plan/risk"
)

// place is a waiting ticket with the parts of its score.
type place struct {
	job                         *Job
	known                       bool // the class of its plan is one of the known ones
	impact, risk, urgency, cost int
}

func (p place) score() int { return p.impact + p.urgency - p.risk - p.cost }

// rank returns the tickets that wait without a request, the highest score first. Equal scores keep
// their arrival order, and a ticket without a known risk class is last, whatever its age.
// It is only for the reader: nothing starts a job by it.
func rank(jobs []*Job, now time.Time) []place {
	strictest := risk.Rank("no such class")
	var out []place
	for _, j := range jobs {
		if j.Outcome != Waiting || j.ready || len(j.Requests) > 0 {
			continue
		}
		// Impact and cost stay 0, because nothing stores them yet.
		p := place{job: j, risk: risk.Rank(j.class), urgency: max(0, int(now.Sub(j.Began)/(24*time.Hour)))}
		if p.known = j.class != "" && p.risk < strictest; !p.known {
			p.risk = strictest
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b place) int {
		if a.known != b.known {
			if a.known {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.score(), a.score()), a.job.Began.Compare(b.job.Began))
	})
	return out
}

// waiting writes the ranked tickets, and nothing when none waits.
func waiting(w io.Writer, jobs []*Job, now time.Time) {
	places := rank(jobs, now)
	if len(places) == 0 {
		return
	}
	fmt.Fprintln(w, "\nWaiting, the highest score first. This list does not change the start order:")
	for _, p := range places {
		class := "class " + Plain(p.job.class)
		switch {
		case p.job.class == "":
			class = "no class yet, so last"
		case !p.known:
			class += " is not known, so last"
		}
		fmt.Fprintf(w, "  %s: score %d = impact %d + urgency %d - risk %d - cost %d (%s)\n",
			Plain(p.job.Key), p.score(), p.impact, p.urgency, p.risk, p.cost, class)
	}
}
