package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

const (
	setupA = "aaaaaaaaaaaa"
	setupB = "bbbbbbbbbbbb"
	setupC = "cccccccccccc"
)

func began(setup string) string { return `gate.start {"allow":true,"setup":"` + setup + `"}` }

// later moves records.
func later(recs []audit.Record, by time.Duration) []audit.Record {
	for i, r := range recs {
		at, _ := time.Parse(time.RFC3339Nano, r.At)
		recs[i].At = at.Add(by).Format(time.RFC3339Nano)
	}
	return recs
}

// ran are n merged tickets of a setup that began on a day. The first good ones needed no repair, and all are
// too young for the last number. Without a setup the log does not say it.
func ran(setup string, day, n, good int) (out []audit.Record) {
	for i := range n {
		recs := ticket(1000*day+i, i >= good, darkNow, healthy)
		if setup != "" {
			recs[0].Detail = tape("x", began(setup))[0].Detail
		}
		out = append(out, later(recs, time.Duration(day)*24*time.Hour)...)
	}
	return out
}

func versions(recs ...[]audit.Record) Versions {
	return ByVersion(Of(slices.Concat(recs...), cfg, darkNow), darkNow, 30, "")
}

func TestVersionVerdict(t *testing.T) {
	for name, c := range map[string]struct {
		n, before, now int
		want           string
	}{
		"better":             {20, 8, 16, Better},
		"worse":              {20, 16, 8, Worse},
		"just not clear":     {20, 16, 9, Unclear},
		"the same":           {20, 12, 12, Unclear},
		"all of them":        {20, 20, 20, Unclear},
		"small, but of many": {400, 240, 200, Worse},
	} {
		r := versions(ran(setupA, 0, c.n, c.before), ran(setupB, 1, c.n, c.now))
		if len(r.Versions) != 2 || r.Versions[0].Setup != setupA || r.Versions[0].Verdict != "" {
			t.Fatalf("%s: %+v", name, r.Versions)
		}
		v := r.Versions[1]
		if v.Verdict != c.want || v.Before != setupA || (len(v.Clear) > 0) != (c.want != Unclear) {
			t.Errorf("%s: %q, before %q, %+v", name, v.Verdict, v.Before, v.Clear)
		}
	}

	// One number that is clearly lower counts more than one that is clearly higher.
	mixed := ran(setupB, 1, 20, 18)
	for i := range mixed { // and nobody looked after the merge
		if mixed[i].Action == "after.healthy" {
			mixed[i].Action = "after.unclear"
		}
	}
	v := versions(ran(setupA, 0, 20, 8), mixed).Versions[1]
	if v.Verdict != Worse || len(v.Clear) != 2 || v.Clear[0].Worse || !v.Clear[1].Worse {
		t.Errorf("mixed: %q %+v", v.Verdict, v.Clear)
	}

	// The money decides nothing.
	costly := slices.Concat(ran(setupB, 1, 20, 12), later(tape("a-app-1000", written), 25*time.Hour))
	if v := versions(ran(setupA, 0, 20, 12), costly).Versions[1]; v.Verdict != Unclear || v.Cost.USD != 1.5 {
		t.Errorf("cost: %q %+v", v.Verdict, v.Cost)
	}

	// Each setup is compared with the one right before it.
	r := versions(ran(setupA, 0, 20, 18), ran(setupB, 1, 20, 4), ran(setupC, 2, 20, 18))
	if r.Versions[1].Verdict != Worse || r.Versions[2].Verdict != Better || r.Versions[2].Before != setupB {
		t.Errorf("three: %+v", r.Versions)
	}
}

func TestVersionTooFewJobs(t *testing.T) {
	for name, n := range map[string][2]int{"now": {20, 19}, "before": {19, 20}, "both": {19, 19}} {
		v := versions(ran(setupA, 0, n[0], n[0]), ran(setupB, 1, n[1], 0)).Versions[1]
		if v.Verdict != TooFew || len(v.Clear) != 0 {
			t.Errorf("%s: %q %+v", name, v.Verdict, v.Clear)
		}
	}
	// What still runs or waits for its plan is shown, and does not count.
	open := later(slices.Concat(tape("a-app-9001", began(setupB), plan), tape("a-app-9002", began(setupB), plan, `approval.wanted {}`)), darkNow.Sub(begin)-time.Hour)
	v := versions(ran(setupA, 0, 20, 20), ran(setupB, 1, 19, 0), open).Versions[1]
	if v.Verdict != TooFew || v.Tickets != 21 || v.Ended != 19 {
		t.Errorf("open: %q, %d of %d", v.Verdict, v.Ended, v.Tickets)
	}
	// One that stopped counts.
	stop := tape("a-app-9003", began(setupB), `job.failed {"result":{"reason":"EOF"}}`)
	v = versions(ran(setupA, 0, 20, 20), later(ran(setupB, 1, 19, 0), time.Hour), later(stop, 26*time.Hour)).Versions[1]
	if v.Verdict != Worse || v.Ended != 20 {
		t.Errorf("stopped: %q, %d", v.Verdict, v.Ended)
	}
}

func TestVersionNotRecorded(t *testing.T) {
	// Between two setups, so that it would be a side of the verdict if it could be one.
	r := versions(ran(setupA, 0, 20, 18), ran("", 1, 20, 0), ran(setupB, 2, 20, 18))
	if len(r.Versions) != 3 || r.Versions[1].Setup != "" || r.Versions[1].Tickets != 20 || r.Tickets != 60 {
		t.Fatalf("%+v", r.Versions)
	}
	if v := r.Versions[1]; v.Verdict != "" || v.Before != "" {
		t.Errorf("the old records got a verdict: %+v", v)
	}
	if v := r.Versions[2]; v.Before != setupA || v.Verdict != Unclear {
		t.Errorf("compared with %q: %q", v.Before, v.Verdict)
	}
	var b strings.Builder
	r.Text(&b)
	if !strings.Contains(b.String(), "\nversion not recorded: 20 tickets") {
		t.Errorf("no group of its own:\n%s", b.String())
	}

	// Which setup a ticket has: the last one that was allowed to start before the first request.
	for name, c := range map[string]struct {
		want  string
		lines []string
	}{
		"a later run":            {setupB, []string{began(setupA), `job.failed {}`, began(setupB)}},
		"a start that was no":    {setupA, []string{began(setupA), `job.failed {}`, `gate.start {"allow":false,"setup":"` + setupB + `"}`}},
		"after the request":      {setupA, []string{began(setupA), plan, opened, began(setupB)}},
		"after a kill":           {setupA, []string{began(setupA), plan, `autonomy.opened {"repo":"a/app"}`, began(setupB)}},
		"an older program after": {"", []string{began(setupA), `job.failed {}`, start}},
	} {
		if j := one(t, cfg, begin.Add(time.Hour), c.lines...); j.setup != c.want {
			t.Errorf("%s: %q, wanted %q", name, j.setup, c.want)
		}
	}
}

func TestResultsByVersion(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for i, setup := range []string{"", setupA, setupB} {
		job := fmt.Sprintf("a-app-%d", i+1)
		for _, r := range tape(job, began(setup), plan, written, passed, opened) {
			if _, err := log.Append("me", r.Action, job, r.Detail); err != nil {
				t.Fatal(err)
			}
		}
	}
	e := command.Env{Config: cfg, Data: data}
	got, err := printed(t, e, "--by", "version")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"all projects, by version: 3\n", "\nversion not recorded: 1 ticket, ", "\nversion " + setupA + ": 1 ticket, ", "\nversion " + setupB + ": 1 ticket, "} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for name, n := range map[string]int{"a request at the first try": 3, "merged without a person": 3, "checked after the merge": 3, "still good 7 days after the merge": 3, "1.50 US dollars": 6, "too few jobs: 1 here and 1 before": 1} {
		if strings.Count(got, name) != n {
			t.Errorf("%q is there %d times, wanted %d:\n%s", name, strings.Count(got, name), n, got)
		}
	}

	raw, err := printed(t, e, "--by=version", "--json", "--project", "shop")
	if err != nil {
		t.Fatal(err)
	}
	var v Versions
	if err := json.Unmarshal([]byte(raw), &v); err != nil || v.Tickets != 3 || len(v.Versions) != 3 || v.Versions[2].Before != setupA || v.Versions[2].Verdict != TooFew {
		t.Errorf("%v: %s", err, raw)
	}
	for _, args := range [][]string{{"--by", "model"}, {"--by="}, {"--by", "version", "--project", "nowhere"}, {"--by", "version", "--target", "0.1"}} {
		if out, err := printed(t, e, args...); err == nil {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	for _, args := range [][]string{nil, {"--json"}} { // without the flag nothing is new
		if out, err := printed(t, e, args...); err != nil || strings.Contains(out, setupA) || strings.Contains(out, "version") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
}
