package audit

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

func TestProjectDayCap(t *testing.T) {
	none := math.Inf(1)
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := WatchProject(t.Context(), l, "me", "A-1", "A", none, none, 1)
	defer done()
	if err := Report(ctx, "writer", "m", usd(1)); err != nil {
		t.Fatal("exactly the cap must pass:", err)
	}
	if err := Report(ctx, "writer", "m", usd(.5)); !errors.Is(err, ErrLimit) || !strings.HasSuffix(err.Error(), "(usd_per_project_day)") || Limit(ctx) == nil {
		t.Error("a run went over the cap of its project:", err)
	}

	// The cap holds after a restart too, and only for this project.
	if l, err = Open(path); err != nil {
		t.Fatal(err)
	}
	a, done := WatchProject(t.Context(), l, "me", "A-2", "A", none, none, 1)
	defer done()
	if err := Limit(a); err == nil || !strings.HasSuffix(err.Error(), "(usd_per_project_day)") {
		t.Error("a new run of A started:", err)
	}
	b, done := WatchProject(t.Context(), l, "me", "B-1", "B", none, none, 1)
	defer done()
	if err := errors.Join(Limit(b), Report(b, "writer", "m", usd(.7))); err != nil {
		t.Error("A stopped B:", err)
	}
	free, done := WatchProject(t.Context(), l, "me", "A-3", "A", none, none, none)
	defer done()
	if err := Limit(free); err != nil {
		t.Error("stopped without a cap:", err)
	}
	nobody, done := Watch(t.Context(), l, "me", "measure", none, none)
	defer done()
	if err := errors.Join(Limit(nobody), Report(nobody, "reviewer", "m", usd(9))); err != nil {
		t.Error("work without a project was stopped:", err)
	}
	day, done := WatchProject(t.Context(), l, "me", "B-2", "B", none, 11, 1)
	defer done()
	if err := Limit(day); err == nil || !strings.Contains(err.Error(), "(usd_per_day)") {
		t.Error("the limit of the day does not count all projects:", err)
	}

	recs, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	used, refused := map[string]float64{}, false
	for _, r := range recs {
		var s ProjectSpend
		if r.Action == "usage" {
			if err := json.Unmarshal(r.Detail, &s); err != nil {
				t.Fatal(err)
			}
			used[s.Project] += s.Usage.USD
			if s.Project == "" && strings.Contains(string(r.Detail), "project") {
				t.Errorf("an empty name is written: %s", r.Detail)
			}
		}
		refused = refused || r.Action == "limit" && r.Job == "A-2" && strings.Contains(string(r.Detail), "(usd_per_project_day)")
	}
	if used["A"] != 1.5 || used["B"] != .7 || used[""] != 9 || !refused {
		t.Error("records:", used, refused)
	}
}

// Runs of one project that work at the same time share its cap, and yesterday does not count.
func TestProjectCapIsShared(t *testing.T) {
	l := Discard()
	one, done := WatchProject(t.Context(), l, "me", "A-1", "A", 9, 9, 1)
	defer done()
	two, done := WatchProject(t.Context(), l, "me", "A-2", "A", 9, 9, 1)
	defer done()
	guess := usd(.6)
	guess.Estimated = true
	if err := Report(one, "writer", "m", guess); err != nil {
		t.Fatal(err)
	}
	if err := Report(two, "writer", "m", usd(.6)); err == nil || !strings.Contains(err.Error(), "an estimate that is not billed (usd_per_project_day)") {
		t.Error("two runs passed the cap together:", err)
	}

	var s spent
	detail, _ := json.Marshal(ProjectSpend{Spend{"writer", "m", usd(5)}, "A"})
	s.add(Record{Action: "usage", At: "2027-01-04T23:59:59Z", Detail: detail})
	s.add(Record{Action: "usage", At: "2027-01-05T00:00:01Z", Detail: detail})
	if s["2027-01-05"].projects["A"].usd != 5 {
		t.Error("the day before counts:", s)
	}
}

func TestProjectCapWithoutPrice(t *testing.T) {
	none := math.Inf(1)
	for name, u := range map[string]contract.Usage{"nothing known": {}, "only tokens": {InputTokens: 5}} {
		ctx, done := WatchProject(t.Context(), Discard(), "me", "A-1", "A", none, none, 5)
		if err := Report(ctx, "writer", "m", u); !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "no price") || Limit(ctx) == nil {
			t.Errorf("%s: the run goes on: %v", name, err)
		}
		done()
		ctx, done = WatchProject(t.Context(), Discard(), "me", "A-1", "A", none, none, none)
		if err := Report(ctx, "writer", "m", u); err != nil {
			t.Errorf("%s: control, no limit at all: %v", name, err)
		}
		done()
	}
}
