package afterwards

import (
	"fmt"
	"slices"
	"testing"

	"github.com/itumor/proofmill/factory/results"
)

// sampleNames returns two jobs whose names are picked, and one whose name is not.
func sampleNames() (picked []string, other string) {
	for i := 0; len(picked) < 2 || other == ""; i++ {
		if name := fmt.Sprintf("acme-app-%d", i); !results.Picks(name) {
			other = name
		} else if len(picked) < 2 {
			picked = append(picked, name)
		}
	}
	return picked, other
}

func TestSamplePicked(t *testing.T) {
	x := newScene(t, "acme/app")
	names, other := sampleNames()
	alone, person := names[0], names[1]
	add := func(job, action string, detail any) {
		t.Helper()
		if _, err := x.log.Append("test", action, job, detail); err != nil {
			t.Fatal(err)
		}
	}
	for i, job := range []string{alone, person, other} {
		id := fmt.Sprint(100 + i)
		url := x.hub.URL + "/acme/app/pull/" + id
		add(job, "gate.start", obj{"allow": true})
		add(job, "job.opened", obj{"result": obj{"state": "opened", "requests": []string{url}}})
		if job != person {
			add(job, "autonomy.merging", obj{"repo": "acme/app", "id": id, "head": "h"})
			add(job, "autonomy.outcome", obj{"repo": "acme/app", "id": id, "head": "h", "merged": true})
		}
		add(job, "request.state", Followed{Repo: "acme/app", URL: url, State: "merged"})
	}
	picked := func() (jobs []string) {
		t.Helper()
		recs, err := x.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.Action == "sample.picked" {
				jobs = append(jobs, r.Job)
			}
		}
		return jobs
	}
	if err := x.look(Options{Job: person}); err != nil {
		t.Fatal(err)
	}
	if got := picked(); len(got) != 0 {
		t.Fatalf("a look at another job picked %q", got)
	}
	for range 3 { // the same look again writes nothing new
		x.must()
		if got := picked(); !slices.Equal(got, []string{alone}) {
			t.Fatalf("picked %q, wanted only %s", got, alone)
		}
	}
	if _, err := Merge(t.Context(), x.env); err != nil {
		t.Fatal(err)
	}
	if got := picked(); len(got) != 1 {
		t.Errorf("a sweep picked it again: %q", got)
	}
}
