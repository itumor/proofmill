package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// night collects jobs that run one after the other, an hour apart.
type night struct {
	recs []audit.Record
	at   time.Time
}

func (n *night) job(key string, lines ...string) {
	for _, r := range tape(key, lines...) {
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		r.At = at.Add(n.at.Sub(begin)).Format(time.RFC3339Nano)
		n.recs = append(n.recs, r)
	}
	n.at = n.at.Add(time.Hour)
}

// verdict is a round in which the check go: go test had this result.
func verdictOf(repo, result string, tests ...string) string {
	d := map[string]any{"repo": repo, "evidence": []any{map[string]string{"name": "go: go test", "result": result}}, "failed_before": []any{}}
	if len(tests) > 0 {
		d["failed_before"] = []any{map[string]string{"check": "go: go test", "tests": strings.Join(tests, "\n")}}
	}
	b, _ := json.Marshal(d)
	return "round " + string(b)
}

func TestBrokenBeforeNeedsTwoJobs(t *testing.T) {
	bad, good := verdictOf("a/app", "skipped", "TestA"), verdictOf("a/app", "passed")
	n := &night{at: begin}
	says := func(what string, want ...string) {
		t.Helper()
		var got []string
		for _, b := range BrokenBefore(n.recs, cfg) {
			got = append(got, b.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q", what, got)
		}
	}
	const line = "Shop: the check go: go test fails without a change since 2027-01-04 08:03 UTC. Nothing merges alone until it passes."
	n.job("a-app-1", start, plan, allowed, bad, bad, opened)
	says("one job with two rounds")
	n.job("a-app-1", start, bad, opened)
	says("the same job again")

	n = &night{at: begin}
	n.job("a-app-1", start, plan, allowed, bad, opened)
	n.job("a-app-2", start, plan, allowed, bad)
	says("a job that works still")
	n.job("a-app-2", `job.waiting {}`)
	says("a job that was drained")
	n.job("a-app-2", start, `job.refused {}`)
	says("two jobs", line)
	n.job("a-app-3", start, plan, allowed, bad, opened)
	says("three jobs", line)
	n.job("a-app-4", start, plan, allowed, good)
	says("a job in which it passed works still", line)
	n.job("a-app-4", opened)
	says("a job in which it passed")
	n.job("a-app-5", start, plan, allowed, bad, opened)
	says("one more job")
	n.job("a-app-6", start, plan, allowed, bad, opened)
	says("it is broken again", strings.Replace(line, "2027-01-04 08:03", "2027-01-04 15:03", 1))

	// The last word of a job counts, a check of another repo says nothing about this one, and one name is one line.
	two := &config.Config{Connections: cfg.Connections, Routes: []config.Route{route("Shop", "a/app")}}
	two.Routes[0].To.Repos = []string{"a/app", "a/web"}
	n = &night{at: begin}
	n.job("a-app-1", start, plan, bad, good, opened)
	n.job("a-app-2", start, plan, bad, opened)
	both := `plan {"plan":{"changes":[{"repo":"a/app"},{"repo":"a/web"}]}}`
	n.job("a-app-3", start, both, bad, verdictOf("a/web", "passed"), opened)
	if got := BrokenBefore(n.recs, two); len(got) != 1 || len(got[0].hits) != 2 {
		t.Errorf("two repos: %+v", got)
	}
	n.job("a-app-4", start, both, bad, verdictOf("a/web", "skipped", "TestW"), opened)
	n.job("a-app-5", start, both, bad, verdictOf("a/web", "skipped", "TestW"), opened)
	if got := BrokenBefore(n.recs, two); len(got) != 1 {
		t.Errorf("one name in two repos: %+v", got)
	}
}

func TestBrokenBeforeOtherSkips(t *testing.T) {
	other := []string{verdictOf("a/app", "skipped"), verdictOf("a/app", "failed"), `round {"repo":"a/app","evidence":[]}`,
		`round {"repo":"a/app","evidence":[{"name":"go: go test","result":"skipped","summary":"no matching file"}]}`} // of an older version
	n := &night{at: begin}
	for i, o := range slices.Concat(other, other) {
		n.job(fmt.Sprintf("a-app-%d", i), start, plan, allowed, o, opened)
	}
	if got := BrokenBefore(n.recs, cfg); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	// They say nothing, so they do not end it either.
	bad := verdictOf("a/app", "skipped", "TestA")
	n = &night{at: begin}
	n.job("a-app-1", start, plan, allowed, bad, opened)
	for i, o := range other {
		n.job(fmt.Sprintf("a-app-1%d", i), start, plan, allowed, o, opened)
	}
	n.job("a-app-2", start, plan, allowed, bad, opened)
	for i, o := range other {
		n.job(fmt.Sprintf("a-app-2%d", i), start, plan, allowed, o, opened)
	}
	if got := BrokenBefore(n.recs, cfg); len(got) != 1 || len(got[0].hits) != 2 {
		t.Errorf("%+v", got)
	}
}

func TestBrokenBeforeComesBack(t *testing.T) {
	names := []string{"TestA", "Test`b`", "@team [x](http://evil.example) #1", strings.Repeat("x", 300)}
	for i := range 20 {
		names = append(names, fmt.Sprintf("TestMore%d", i))
	}
	n := &night{at: begin}
	n.job("a-app-1", start, plan, allowed, verdictOf("a/app", "skipped", names...), opened)
	n.job("a-app-2", start, plan, allowed, verdictOf("a/app", "skipped", names[0]), opened)
	recur := func(now time.Time, skip func(string) bool, after time.Time) []Recurring {
		return Recur(n.recs, cfg, "Shop", now, skip, map[string]time.Time{"fails without a change: go: go test": after})
	}
	got := recur(n.at, nobody, time.Time{})
	if len(got) != 1 || got[0].Cause != "fails without a change: go: go test" || !slices.Equal(got[0].Jobs, []Struck{{"a-app-1", atChecks}, {"a-app-2", atChecks}}) {
		t.Fatalf("%+v", got)
	}
	if len(got[0].Tests) != mostTests || got[0].More != len(names)-mostTests || got[0].Tests[0] != "TestA" {
		t.Errorf("%d more than %q", got[0].More, got[0].Tests)
	}
	for _, name := range got[0].Tests {
		if len(name) > longestName || strings.ContainsAny(name, "`@#[]()<>\n") || strings.Contains(name, "//") {
			t.Errorf("%q", name)
		}
	}
	for what, got := range map[string][]Recurring{
		"a job that does not count": recur(n.at, func(job string) bool { return job == "a-app-1" }, time.Time{}),
		"a ticket told the first":   recur(n.at, nobody, begin.Add(30*time.Minute)),
		"older than 7 days":         recur(n.at.Add(Watched), nobody, time.Time{}),
		"another project":           Recur(n.recs, cfg, "Other", n.at, nobody, nil),
	} {
		if len(got) != 0 {
			t.Errorf("%s: %+v", what, got)
		}
	}
}
