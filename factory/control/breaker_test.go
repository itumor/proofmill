package control

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

var noon = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

func happened(ago time.Duration, action, job, detail string) audit.Record {
	return audit.Record{At: noon.Add(-ago).Format(time.RFC3339Nano), Action: action, Job: job, Detail: json.RawMessage(detail)}
}

func reading(t *testing.T, settings map[string]any, recs []audit.Record, i int) Reading {
	t.Helper()
	got, err := BreakerOf(settings).Read(recs, noon)
	if err != nil || len(got) != 2 {
		t.Fatalf("%v, %v", got, err)
	}
	return got[i]
}

func TestBreakerCountsFailedJobs(t *testing.T) {
	five := map[string]any{"window_minutes": 30.0, "failed_jobs": 5.0}
	var recs []audit.Record
	for i := range 4 {
		recs = append(recs, happened(time.Duration(i)*time.Minute, "job.failed", fmt.Sprint("T-", i), `{}`))
	}
	recs = append(recs,
		happened(time.Minute, "job.failed", "T-0", `{}`), // the same job again
		happened(time.Minute, "job.opened", "T-8", `{}`),
		happened(31*time.Minute, "job.failed", "T-9", `{}`)) // too old
	if r := reading(t, five, recs, 0); r.Trips() || r.String() != "failed_jobs 4 of 5 in 30 minutes, would not trip" {
		t.Error(r)
	}
	recs = append(recs, happened(30*time.Minute, "job.failed", "U-1", `{}`)) // the edge belongs to the window
	if r := reading(t, five, recs, 0); !r.Trips() || r.String() != "failed_jobs 5 of 5 in 30 minutes, would trip" {
		t.Error(r)
	}
	// Without settings the defaults count, and their window holds the old one too.
	if r := reading(t, nil, recs, 0); r.String() != "failed_jobs 6 of 5 in 60 minutes, would trip" {
		t.Error(r)
	}
	// A window longer than any time.Duration does not turn around.
	if r := reading(t, map[string]any{"window_minutes": 1e300}, recs, 0); r.Count != 6 {
		t.Error(r)
	}
	if _, err := BreakerOf(nil).Read([]audit.Record{{Seq: 1, At: "soon", Action: "job.failed"}}, noon); err == nil {
		t.Error("a record without a time is not counted, and nobody hears of it")
	}
}

func TestBreakerCountsBrokenMains(t *testing.T) {
	recs := []audit.Record{
		happened(time.Minute, "autonomy.main", "A-1", `{"route":"one","repo":"a/one","ci":"failed"}`),
		happened(time.Minute, "after.broken", "A-1", `{"job":"A-1","repo":"a/one","state":"broken"}`), // the same one
		happened(time.Minute, "autonomy.main", "A-2", `{"route":"one","repo":"a/one","ci":"passed"}`),
		happened(time.Minute, "after.healthy", "A-3", `{"repo":"a/one"}`),
		happened(61*time.Minute, "after.broken", "A-4", `{"repo":"a/one"}`),
	}
	if r := reading(t, nil, recs, 1); r.String() != "broken_mains 1 of 2 in 60 minutes, would not trip" {
		t.Error(r)
	}
	other := append(recs[:len(recs):len(recs)], happened(time.Minute, "after.broken", "B-1", `{"repo":"b/two"}`)) // another route
	if r := reading(t, nil, other, 1); r.String() != "broken_mains 2 of 2 in 60 minutes, would trip" {
		t.Error(r)
	}
	second := append(recs[:len(recs):len(recs)], happened(time.Minute, "after.broken", "A-1", `{"repo":"a/two"}`)) // the same job, another repo
	if r := reading(t, map[string]any{"broken_mains": 3.0}, second, 1); r.Count != 2 || r.Trips() {
		t.Error(r)
	}
}
