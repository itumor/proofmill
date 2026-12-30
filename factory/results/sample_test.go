package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// pickedNames returns the first n names of jobs that are picked, or that are not.
func pickedNames(picked bool, n int) (out []string) {
	for i := 0; len(out) < n; i++ {
		if name := fmt.Sprintf("a-app-%d", i); Picks(name) == picked {
			out = append(out, name)
		}
	}
	return out
}

func TestSamplePick(t *testing.T) {
	// These answers never change, or a job of an old log would come and go.
	fixed := map[string]bool{}
	const all = 20000
	n := 0
	for i := range all {
		name := fmt.Sprintf("acme-app-%d", i)
		if Picks(name) {
			n++
		}
		if i < 100 {
			fixed[name] = Picks(name)
		}
	}
	if n < all*8/100 || n > all*12/100 {
		t.Errorf("%d of %d are picked, which is not about one in ten", n, all)
	}
	var got []string
	for i := range 100 {
		if name := fmt.Sprintf("acme-app-%d", i); fixed[name] {
			got = append(got, name)
		}
	}
	if want := []string{"acme-app-4", "acme-app-43", "acme-app-48", "acme-app-53", "acme-app-73", "acme-app-88"}; !slices.Equal(got, want) {
		t.Errorf("picked %q, wanted %q", got, want)
	}

	// Only a job whose every request the factory merged is due, and only until it is recorded.
	now := begin.Add(24 * time.Hour)
	yes, no := pickedNames(true, 1)[0], pickedNames(false, 1)[0]
	done := []string{start, plan, allowed, passed, opened, merging, outcome, merged}
	for name, c := range map[string]struct {
		job   string
		lines []string
		want  bool
	}{
		"merged by the factory":    {yes, done, true},
		"it broke something":       {yes, append(slices.Clone(done), broken), true},
		"the name is not picked":   {no, done, false},
		"merged by a person":       {yes, []string{start, plan, allowed, passed, opened, merged}, false},
		"not merged yet":           {yes, []string{start, plan, allowed, passed, opened, merging}, false},
		"recorded already":         {yes, append(slices.Clone(done), "sample.picked"), false},
		"recorded and judged":      {yes, append(slices.Clone(done), "sample.picked", `sample.judged {"answer":"right"}`), false},
		"one of two by the person": {yes, []string{start, `job.opened {"result":{"requests":["` + url + `","https://forge.example/a/web/pull/1"]}}`, merging, outcome, merged, `request.state {"repo":"a/web","url":"https://forge.example/a/web/pull/1","state":"merged"}`}, false},
	} {
		if got := Due(tape(c.job, c.lines...), cfg, now); (len(got) == 1) != c.want {
			t.Errorf("%s: %d jobs are due", name, len(got))
		}
	}
}

func TestSampleShare(t *testing.T) {
	now := begin.Add(24 * time.Hour)
	sum := func(answers ...string) Report {
		var recs []audit.Record
		for i, name := range pickedNames(true, len(answers)) {
			lines := []string{start, plan, allowed, passed, opened, merging, outcome, merged}
			if answers[i] != "none" {
				lines = append(lines, "sample.picked")
			}
			if answers[i] != "none" && answers[i] != "waits" {
				lines = append(lines, "sample.judged "+answers[i])
			}
			recs = append(recs, tape(name, lines...)...)
		}
		return Sum(Of(recs, cfg, now), now, 30, "")
	}
	const right, wrong = `{"answer":"right"}`, `{"answer":"wrong","kind":"incomplete"}`

	r := sum(right, wrong, right, right, "waits", "none")
	says(t, r, "judged samples that were wrong", "1 of 4")
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"sample":{"n":1,"of":4}`; !strings.Contains(string(raw), want) {
		t.Errorf("no %s in %s", want, raw)
	}
	says(t, sum("waits", "none"), "judged samples that were wrong", "not measured yet")

	// The first answer counts, one without a pick is none, and neither changes the result or the time of the job.
	lines := []string{start, plan, allowed, passed, opened, merging, outcome, merged, healthy}
	before := one(t, cfg, now, lines...)
	j := one(t, cfg, now, append(slices.Clone(lines), "sample.picked", "sample.judged "+wrong, "sample.judged "+right, "sample.picked")...)
	if j.Sample == nil || *j.Sample != (Sample{"wrong", "incomplete"}) {
		t.Errorf("%+v", j.Sample)
	}
	if j.Outcome != Good || !j.Last.Equal(before.Last) {
		t.Errorf("an answer changed the job: %s, %s", j.Outcome, j.Last)
	}
	if j := one(t, cfg, now, append(slices.Clone(lines), "sample.judged "+wrong)...); j.Sample != nil {
		t.Errorf("a job that was not picked: %+v", j.Sample)
	}
	if jobs := Of(slices.Concat(tape("a-app-1", append(slices.Clone(lines), "sample.picked")...), tape("a-app-2", append(slices.Clone(lines), "sample.picked", "sample.judged "+right)...)), cfg, now); len(Unjudged(jobs)) != 1 || Unjudged(jobs)[0].Key != "a-app-1" {
		t.Errorf("%d jobs wait for an answer", len(Unjudged(jobs)))
	}
}
