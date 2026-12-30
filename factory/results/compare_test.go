package results

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// version writes a file as `results --json` does: so many tickets, of which the first ones passed, and each at a price.
func version(t *testing.T, all, passed int, usd float64, change func([]Job) []Job) string {
	t.Helper()
	var jobs []Job
	for i := range all {
		j := Job{Key: fmt.Sprintf("a-app-%d", i+1), Outcome: Stopped, Step: atChecks, USD: usd}
		if i < passed {
			j.Outcome, j.Step, j.How = Waiting, atMerge, First
		}
		jobs = append(jobs, j)
	}
	if change != nil {
		jobs = change(jobs)
	}
	return store(t, map[string]any{"jobs": jobs, "roles": []Role{}})
}

func store(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "set.json")
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestCompare(t *testing.T) {
	data := merges(t, 0, 0, false)
	// The first ticket gets another result, or another key.
	first := func(change func(*Job)) func([]Job) []Job {
		return func(jobs []Job) []Job { change(&jobs[0]); return jobs }
	}
	old := version(t, 20, 10, 1, nil)
	noPrice := func(passed int) string {
		var s map[string]any
		b, _ := os.ReadFile(version(t, 20, passed, .1, nil))
		json.Unmarshal(b, &s)
		s["roles"] = []Role{{Role: "writer", Calls: 3, NoPrice: 2}}
		return store(t, s)
	}
	for name, c := range map[string]struct {
		old, now string
		flags    []string
		want     string
	}{
		"more passes at a lower cost":  {old, version(t, 20, 15, .5, nil), nil, "\npropose: the new version passes more tickets and costs no more than the 20.00 US dollars of the old one. 5 tickets passed only with the new version, and 0 only with the old one.\n"},
		"more passes at the same cost": {old, version(t, 20, 11, 1, nil), nil, "\npropose: "},
		"equal passes":                 {old, version(t, 20, 10, .5, nil), nil, "\ndo not propose: the new version does not pass more tickets. 0 tickets"},
		"equal passes of other tickets": {old, version(t, 20, 10, .5, func(jobs []Job) []Job {
			jobs[0], jobs[19] = Job{Key: jobs[0].Key, Outcome: Stopped}, Job{Key: jobs[19].Key, Outcome: Good}
			return jobs
		}), nil, "do not propose: the new version does not pass more tickets. 1 ticket passed only with the new version, and 1 only with the old one."},
		"fewer passes":              {old, version(t, 20, 9, .5, nil), nil, "\ndo not propose: the new version does not pass more"},
		"costs more than the old":   {old, version(t, 20, 15, 1.01, nil), nil, "\ndo not propose: the new version costs more than the 20.00 US dollars of the old one."},
		"costs more, within a cap":  {old, version(t, 20, 15, 1.5, nil), []string{"--max-usd", "30"}, "\npropose: the new version passes more tickets and costs no more than 30.00 US dollars."},
		"over the cap":              {old, version(t, 20, 15, .5, nil), []string{"--max-usd", "9.99"}, "\ndo not propose: the new version costs more than 9.99 US dollars."},
		"a cap of nothing":          {old, version(t, 20, 15, .5, nil), []string{"--max-usd=-0"}, "costs more than 0.00 US dollars."},
		"calls without a price":     {old, noPrice(15), []string{"--max-usd", "30"}, "do not propose: some calls of the new version have no price"},
		"old calls without a price": {noPrice(5), version(t, 20, 15, .1, nil), nil, "\npropose: "},
		"19 tickets":                {version(t, 19, 0, 1, nil), version(t, 19, 19, .5, nil), nil, "\nnot enough data: 19 tickets, and a comparison needs 20.\n"},
		"a higher minimum":          {old, version(t, 20, 20, .5, nil), []string{"--min", "21"}, "\nnot enough data: 20 tickets, and a comparison needs 21.\n"},
		"no tickets":                {version(t, 0, 0, 0, func([]Job) []Job { return []Job{} }), version(t, 0, 0, 0, func([]Job) []Job { return []Job{} }), nil, "\nnot enough data: 0 tickets"},
		"the same tickets in another order": {old, version(t, 20, 15, .1, func(jobs []Job) []Job {
			jobs[0], jobs[19] = jobs[19], jobs[0]
			return jobs
		}), nil, "\npropose: "},
	} {
		out, err := report(t, data, append([]string{"compare", c.old, c.now}, c.flags...)...)
		if err != nil || !strings.Contains(out, c.want) || !strings.HasSuffix(out, "A person decides.\n") {
			t.Errorf("%s: %v, want %q in:\n%s", name, err, c.want, out)
		}
	}
	out, err := report(t, data, "compare", "--min", "20", old, "--max-usd", "50", version(t, 20, 15, .5, nil))
	if err != nil || !strings.Contains(out, "10 of 20 (50 %) passed, 20.00 US dollars\n") || !strings.Contains(out, "15 of 20 (75 %) passed, 10.00 US dollars\n") {
		t.Errorf("both pass rates and costs have to be there: %v\n%s", err, out)
	}

	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"other tickets":       {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.Key = "a-app-99" }))}, "not about the same tickets"},
		"a ticket less":       {[]string{old, version(t, 19, 19, .5, nil)}, "not about the same tickets: only " + old + " has a-app-20"},
		"a ticket more":       {[]string{old, version(t, 24, 24, .5, nil)}, "has a-app-21, a-app-22, a-app-23 and 1 more"},
		"a ticket twice":      {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.Key = "a-app-2" }))}, "is there twice"},
		"still at work":       {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.Outcome = Running }))}, "without a result yet: a-app-1"},
		"old one at work":     {[]string{version(t, 20, 15, .5, first(func(j *Job) { j.Outcome = Running })), old}, "without a result yet: a-app-1"},
		"waits for approval":  {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.Step = atApproval }))}, "without a result yet: a-app-1"},
		"unknown result":      {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.Outcome = "great" }))}, `the result "great"`},
		"a cost below zero":   {[]string{old, version(t, 20, 15, .5, first(func(j *Job) { j.USD = -99 }))}, "cannot be read"},
		"other JSON":          {[]string{old, store(t, map[string]any{"tickets": 20})}, "no list of jobs"},
		"no such file":        {[]string{old, filepath.Join(t.TempDir(), "none")}, "no such file"},
		"one file":            {[]string{old}, "usage"},
		"three files":         {[]string{old, old, old}, "usage"},
		"a minimum too low":   {[]string{old, old, "--min", "19"}, "at least 20"},
		"a cap below zero":    {[]string{old, old, "--max-usd", "-1"}, "amount in US dollars"},
		"a cap that is none":  {[]string{old, old, "--max-usd", "NaN"}, "amount in US dollars"},
		"a cap without limit": {[]string{old, old, "--max-usd", "inf"}, "amount in US dollars"},
	} {
		if out, err := report(t, data, append([]string{"compare"}, c.args...)...); err == nil || !strings.Contains(err.Error(), c.want) || out != "" {
			t.Errorf("%s: %v, want %q\n%s", name, err, c.want, out)
		}
	}
}

// What the command reads is what `results --json` prints, and a merge that broke something did not pass.
func TestCompareReadsResults(t *testing.T) {
	var files []string
	for _, broken := range []int{6, 2} {
		out, err := report(t, merges(t, 20, broken, false), "--json", "--days", "3650")
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, store(t, json.RawMessage(out)))
	}
	out, err := report(t, t.TempDir(), "compare", files[0], files[1]) // it needs no audit log
	if err != nil || !strings.Contains(out, "14 of 20 (70 %) passed") || !strings.Contains(out, "18 of 20 (90 %) passed") || !strings.Contains(out, "\npropose: ") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestPassed(t *testing.T) {
	late := begin.Add(100 * time.Hour)
	done := []string{start, plan, allowed, written, passed, `job.opened {"result":{"requests":["` + url + `"]}}`}
	with := func(more ...string) []string { return append(done[:len(done):len(done)], more...) }
	merged := `request.state {"repo":"a/app","url":"` + url + `","state":"merged"}`
	for name, c := range map[string]struct {
		lines        []string
		passed, open bool
	}{
		"merged and good":       {with(merged, `after.healthy {"repo":"a/app"}`), true, false},
		"merged, not checked":   {with(merged), true, false},
		"merged and broke":      {with(merged, `after.broken {"repo":"a/app"}`), false, false},
		"closed":                {with(`request.state {"repo":"a/app","url":"` + url + `","state":"closed"}`), false, false},
		"request open":          {done, true, false},
		"red request":           {with(`request.state {"repo":"a/app","url":"` + url + `","state":"open","ci":"failed"}`), false, false},
		"stopped":               {[]string{start, plan, `job.failed {}`}, false, false},
		"plan to approve":       {[]string{start, plan, `approval.wanted {}`, `job.waiting {"result":{"reason":"approve it"}}`}, false, true},
		"requests switched off": {[]string{start, plan, `job.checked {}`}, false, true},
	} {
		var j Job
		b, err := json.Marshal(one(t, cfg, late, c.lines...))
		if err == nil {
			err = json.Unmarshal(b, &j) // only what the file has counts
		}
		if err != nil || j.passed() != c.passed || j.open() != c.open {
			t.Errorf("%s: passed %v, open %v, %v: %s", name, j.passed(), j.open(), err, b)
		}
	}
	if got := (&saved{name: "a\x1b[2J", jobs: map[string]Job{}, cost: Money{USD: math.Pi, Estimated: true, Highest: true}, calls: 1}).text(); strings.Contains(got, "\x1b") ||
		!strings.Contains(got, "3.14 US dollars, in part or in full an estimate that nobody bills, in part the highest possible price, not counting 1 call without a price") {
		t.Error(got)
	}
}
