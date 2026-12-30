package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	merging = `autonomy.merging {"repo":"a/app","id":"1","head":"h"}`
	outcome = `autonomy.outcome {"repo":"a/app","id":"1","head":"h","merged":true}`
	healthy = `after.healthy {"repo":"a/app"}`
	broken  = `after.broken {"repo":"a/app","reason":"test failed"}`
)

func mergedAt(at time.Time) string {
	return fmt.Sprintf(`request.state {"repo":"a/app","url":"%s","state":"merged","merged_at":"%s"}`, url, at.Format(time.RFC3339))
}

// says checks the line of a number in the text.
func says(t *testing.T, r Report, name, want string) {
	t.Helper()
	var b strings.Builder
	r.Text(&b)
	for l := range strings.Lines(b.String()) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), name+" "); ok {
			if got := strings.TrimSpace(v); got != want {
				t.Errorf("%s: %q, wanted %q", name, got, want)
			}
			return
		}
	}
	t.Errorf("no line %q in:\n%s", name, b.String())
}

func TestAloneNumbers(t *testing.T) {
	now := begin.Add(10 * 24 * time.Hour)
	recs := slices.Concat(
		tape("a-app-1", start, plan, allowed, passed, opened, merging, outcome, merged, healthy),
		tape("a-app-2", start, plan, allowed, `round {"repo":"a/app","refused":"x"}`, passed, opened, outcome, merged, healthy), // by a person
		tape("a-app-3", start, plan, allowed, passed, opened, merging, outcome, merged, broken),
		tape("a-app-4", start, plan, allowed, passed, opened, merging, outcome, mergedAt(now.Add(-2*24*time.Hour)), healthy),
		tape("a-app-5", start, `job.failed {"result":{"reason":"EOF"}}`),
	)
	r := Sum(Of(recs, cfg, now), now, 30, "")
	says(t, r, "a request at the first try", "3 of 5")
	says(t, r, "merged without a person", "3 of 4")
	says(t, r, "checked after the merge", "4 of 4")
	says(t, r, "still good 7 days after the merge", "2 of 3")
	var b strings.Builder
	r.Text(&b)
	first, far := strings.Index(b.String(), "a request at the first try"), strings.Index(b.String(), "How far they came")
	if first < 0 || first > far {
		t.Errorf("the four numbers do not come first:\n%s", b.String())
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `"alone":{"first_try":{"n":3,"of":5},"without_person":{"n":3,"of":4},"checked":{"n":4,"of":4},"still_good":{"n":2,"of":3}}`
	if !strings.Contains(string(raw), want) {
		t.Errorf("no %s in %s", want, raw)
	}

	for name, c := range map[string]struct {
		lines         []string
		checked, good Part
	}{
		"exactly 7 days old":  {[]string{mergedAt(now.Add(-Proven)), healthy}, Part{1, 1}, Part{1, 1}},
		"a second too young":  {[]string{mergedAt(now.Add(-Proven + time.Second)), healthy}, Part{1, 1}, Part{}},
		"time not known":      {[]string{`request.state {"repo":"a/app","url":"` + url + `","state":"merged"}`, healthy}, Part{1, 1}, Part{}},
		"nobody checked":      {[]string{merged}, Part{0, 1}, Part{0, 1}},
		"no clear answer":     {[]string{merged, `after.unclear {"repo":"a/app"}`}, Part{0, 1}, Part{0, 1}},
		"good, then reverted": {[]string{merged, healthy, `autonomy.revert {}`}, Part{1, 1}, Part{0, 1}},
	} {
		j := one(t, cfg, now, append([]string{start, plan, allowed, passed, opened}, c.lines...)...)
		if a := Sum([]*Job{j}, now, 30, "").Alone; a.Checked != c.checked || a.StillGood != c.good {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestAloneEmptyLog(t *testing.T) {
	r := Sum(Of(nil, cfg, begin), begin, 30, "")
	var b strings.Builder
	r.Text(&b)
	for _, name := range []string{"a request at the first try", "merged without a person", "checked after the merge", "still good 7 days", " of 0", "%"} {
		if strings.Contains(b.String(), name) {
			t.Errorf("an empty log prints %q:\n%s", name, b.String())
		}
	}
	if r.Alone != (Alone{}) {
		t.Errorf("%+v", r.Alone)
	}

	now := begin.Add(time.Hour)
	r = Sum(Of(tape("a-app-1", start, plan, allowed, passed, opened), cfg, now), now, 30, "")
	says(t, r, "a request at the first try", "1 of 1")
	for _, name := range []string{"merged without a person", "checked after the merge", "still good 7 days after the merge"} {
		says(t, r, name, "not measured yet")
	}
}

func TestAloneWhoMerged(t *testing.T) {
	const (
		web       = "https://forge.example/a/web/pull/1" // the same id in another repo
		both      = `job.opened {"result":{"requests":["` + url + `","` + web + `"]}}`
		webMerged = `request.state {"repo":"a/web","url":"` + web + `","state":"merged","merged_at":"2027-01-04T09:00:00Z"}`
		webTry    = `autonomy.merging {"repo":"a/web","id":"1","head":"w"}`
		webDone   = `autonomy.outcome {"repo":"a/web","id":"1","head":"w","merged":true}`
		refused   = `autonomy.merge_failed {"repo":"a/app","id":"1","head":"h"}`
	)
	now := begin.Add(24 * time.Hour)
	for name, c := range map[string]struct {
		lines []string
		alone bool
	}{
		"the factory":                      {[]string{opened, merging, outcome, merged}, true},
		"without request.state":            {[]string{opened, merging, outcome}, true},
		"no autonomy records":              {[]string{opened, merged}, false},
		"no try":                           {[]string{opened, outcome, merged}, false},
		"no outcome":                       {[]string{opened, merging, merged}, false},
		"refused, then a person":           {[]string{opened, merging, refused, outcome, merged}, false},
		"refused, then the factory":        {[]string{opened, merging, refused, merging, outcome, merged}, true},
		"another head":                     {[]string{opened, merging, `autonomy.outcome {"repo":"a/app","id":"1","head":"x","merged":true}`, merged}, false},
		"no head":                          {[]string{opened, `autonomy.merging {"repo":"a/app","id":"1"}`, `autonomy.outcome {"repo":"a/app","id":"1","merged":true}`, merged}, false},
		"an older request":                 {[]string{opened, `autonomy.merging {"repo":"a/app","id":"7","head":"h"}`, `autonomy.outcome {"repo":"a/app","id":"7","head":"h","merged":true}`, merged}, false},
		"two, both by the factory":         {[]string{both, merging, outcome, webTry, webDone, merged, webMerged}, true},
		"two, one by a person":             {[]string{both, merging, outcome, webDone, merged, webMerged}, false},
		"two, one that the log leaves out": {[]string{both, merging, outcome, merged, webMerged}, false},
	} {
		j := one(t, cfg, now, append([]string{start, plan, allowed, passed}, c.lines...)...)
		want := Part{0, 1}
		if c.alone {
			want.N = 1
		}
		if got := Sum([]*Job{j}, now, 30, "").Alone.WithoutPerson; got != want {
			t.Errorf("%s: %+v, wanted %+v", name, got, want)
		}
	}
	// A try to merge is no news of the job, so its time stays.
	if j := one(t, cfg, now, start, plan, allowed, passed, opened, merging, refused); !j.Last.Equal(begin.Add(4 * time.Minute)) {
		t.Errorf("the last news is from %s", j.Last)
	}
}
