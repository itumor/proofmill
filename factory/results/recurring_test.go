package results

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

func nobody(string) bool { return false }

// failed is the end of a run with this reason.
func failed(state, reason string) string {
	b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
	return "job." + state + " " + string(b)
}

const retried = `recover {"step":"build","try":1,"cause":"dial tcp: connection refused"}`

func TestRecurringNeedsThreeJobs(t *testing.T) {
	now := begin.Add(2 * time.Hour)
	var recs []audit.Record
	add := func(job string, lines ...string) { recs = append(recs, tape(job, lines...)...) }
	red := failed("refused", `refused: check "SECRET words" failed with exit code 1: SECRET log`)
	add("a-app-1", start, plan, allowed, written, red)
	add("a-app-2", start, plan, allowed, written, red, start, plan, allowed, written, passed, opened) // a later run succeeded
	if got := Recur(recs, cfg, "Shop", now, nobody); len(got) != 0 {
		t.Errorf("two jobs: %+v", got)
	}
	// The name of a check with a repo is not in the cause.
	add("a-app-3", start, plan, allowed, written, failed("refused", `refused: check "plan of a/app: SECRET" failed with exit code 1`))
	got := Recur(recs, cfg, "Shop", now, nobody)
	want := []Struck{{"a-app-1", atBuild}, {"a-app-2", atBuild}, {"a-app-3", atBuild}}
	if len(got) != 1 || got[0].Cause != "check" || got[0].Text != causes["check"].Text || !slices.Equal(got[0].Jobs, want) {
		t.Fatalf("three jobs: %+v", got)
	}
	if got := Recur(recs, cfg, "Other", now, nobody); len(got) != 0 {
		t.Errorf("another project: %+v", got)
	}
	if got := Recur(recs, cfg, "Shop", now, func(job string) bool { return job == "a-app-2" }); len(got) != 0 {
		t.Errorf("a job that does not count: %+v", got)
	}
	if got := Recur(recs, cfg, "Shop", begin.Add(Watched), nobody); len(got) != 1 {
		t.Errorf("within 7 days: %+v", got)
	}
	if got := Recur(recs, cfg, "Shop", now.Add(Watched), nobody); len(got) != 0 {
		t.Errorf("older than 7 days: %+v", got)
	}
	// Three jobs with different causes, and three that a person or the end of the run stopped.
	recs = nil
	add("a-app-1", start, failed("failed", "EOF"))
	add("a-app-2", start, failed("failed", "OOMKilled"))
	add("a-app-3", start, failed("failed", "no such image"))
	for i := range 3 {
		add(fmt.Sprintf("a-app-%d", 4+i), start, failed("failed", "stopped: terminated signal received"))
		add(fmt.Sprintf("a-app-%d", 7+i), start, failed("failed", "stopped: issue reached terminal state"))
	}
	if got := Recur(recs, cfg, "Shop", now, nobody); len(got) != 0 {
		t.Errorf("no common cause: %+v", got)
	}
}

func TestRecurringCountsRepeats(t *testing.T) {
	now := begin.Add(2 * time.Hour)
	var recs []audit.Record
	for i := range 2 {
		recs = append(recs, tape(fmt.Sprintf("a-app-%d", i+1), start, plan, allowed, retried, retried, retried, written, passed, opened)...)
	}
	if got := Recur(recs, cfg, "Shop", now, nobody); len(got) != 0 {
		t.Errorf("two jobs with many repeats: %+v", got)
	}
	// The third one also ended with it.
	recs = append(recs, tape("a-app-3", start, plan, allowed, retried, failed("failed", "dial tcp: connection refused"))...)
	got := Recur(recs, cfg, "Shop", now, nobody)
	if len(got) != 1 || got[0].Cause != "server" || len(got[0].Jobs) != 3 || got[0].Jobs[0] != (Struck{"a-app-1", atBuild}) {
		t.Errorf("%+v", got)
	}
}

// Every cause has a name of its own, or two of them would share a ticket.
func TestCausesHaveNames(t *testing.T) {
	for name, c := range causes {
		if got := named(c); got != name {
			t.Errorf("%s is called %s", name, got)
		}
	}
	for _, c := range []*Cause{stalled, repeat, projectMoney, wrongLabel} {
		if name := named(c); name == "not known" || causes[name] != nil {
			t.Errorf("%q is called %s", c.Text, name)
		}
	}
}
