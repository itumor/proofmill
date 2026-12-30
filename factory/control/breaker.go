package control

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// Breaker holds the thresholds of the breaker for the whole factory. It only counts, and Guard pauses the
// factory with it.
type Breaker struct {
	Minutes     int // the window that ends now
	FailedJobs  int
	BrokenMains int
}

// BreakerOf reads the settings of the block. What is not set has its default.
func BreakerOf(settings map[string]any) Breaker {
	number := func(name string, otherwise int) int {
		if v, ok := settings[name].(float64); ok {
			return int(min(v, 1<<53)) // above it a float is no exact number
		}
		return otherwise
	}
	return Breaker{Minutes: number("window_minutes", 60), FailedJobs: number("failed_jobs", 5), BrokenMains: number("broken_mains", 2)}
}

// Reading is what one threshold of the breaker counts.
type Reading struct {
	Threshold string // its name in the config
	Count     int
	Limit     int
	Minutes   int
}

// Trips reports whether the count reaches the threshold.
func (r Reading) Trips() bool { return r.Count >= r.Limit }

func (r Reading) String() string {
	would := "would not trip"
	if r.Trips() {
		would = "would trip"
	}
	return fmt.Sprintf("%s %d of %d in %d minutes, %s", r.Threshold, r.Count, r.Limit, r.Minutes, would)
}

// Read counts over all routes what happened in the window before now. A job that failed twice is one
// failed job, and a main branch that two watchers found broken after the same job is one broken main.
// What happened before the end of the last pause does not count any more.
func (b Breaker) Read(recs []audit.Record, now time.Time) ([]Reading, error) {
	failed, broken := map[string]bool{}, map[[2]string]bool{}
	for _, r := range recs {
		if r.Action == "breaker.ended" {
			clear(failed)
			clear(broken)
			continue
		}
		if r.Action != "job.failed" && r.Action != "autonomy.main" && r.Action != "after.broken" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil {
			return nil, fmt.Errorf("the time of record %d: %w", r.Seq, err)
		}
		if now.Sub(at).Minutes() > float64(b.Minutes) {
			continue
		}
		if r.Action == "job.failed" {
			failed[r.Job] = true
			continue
		}
		var d struct{ Repo, CI string }
		if err := json.Unmarshal(r.Detail, &d); err != nil {
			return nil, fmt.Errorf("the detail of record %d: %w", r.Seq, err)
		}
		if r.Action == "after.broken" || d.CI == "failed" {
			broken[[2]string{r.Job, d.Repo}] = true
		}
	}
	return []Reading{
		{"failed_jobs", len(failed), b.FailedJobs, b.Minutes},
		{"broken_mains", len(broken), b.BrokenMains, b.Minutes},
	}, nil
}
