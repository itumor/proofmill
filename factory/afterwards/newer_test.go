package afterwards

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// age makes what the factory remembers about the newest commits older, so that no test waits.
func (x *scene) age(d time.Duration) {
	x.t.Helper()
	b, err := os.ReadFile(tipsFile(x.env.Data))
	if os.IsNotExist(err) {
		return
	}
	all := map[string]Asked{}
	if err == nil {
		err = json.Unmarshal(b, &all)
	}
	if err != nil {
		x.t.Fatal(err)
	}
	for k, a := range all {
		a.At = a.At.Add(-d)
		all[k] = a
	}
	b, _ = json.Marshal(all)
	if err := os.WriteFile(tipsFile(x.env.Data), b, 0o600); err != nil {
		x.t.Fatal(err)
	}
}

// settled looks twice, with the time to settle between.
func (x *scene) settled() {
	x.t.Helper()
	x.must()
	x.age(10 * time.Minute)
	x.must()
}

// A newer merge often cancels the checks of the one before.
func TestACancelledCommitIsHealthyThroughANewerOne(t *testing.T) {
	pass := check("test", "completed", "success")
	for name, c := range map[string]struct {
		ago  time.Duration
		own  []map[string]any
		want string
	}{
		"cancelled":          {time.Hour, []map[string]any{check("test", "completed", "cancelled")}, "healthy"},
		"no checks":          {time.Hour, nil, "healthy"},
		"never done":         {2 * time.Hour, []map[string]any{check("test", "in_progress", "")}, "healthy"},
		"after 7 days":       {8 * 24 * time.Hour, nil, "unchecked"},
		"may still begin":    {time.Minute, nil, ""},
		"still running":      {30 * time.Minute, []map[string]any{check("test", "in_progress", "")}, ""},
		"its own run failed": {2 * time.Hour, []map[string]any{check("test", "completed", "failure")}, "broken"},
		"its own run passed": {2 * time.Hour, []map[string]any{pass}, "healthy"},
	} {
		t.Run(name, func(t *testing.T) {
			x, commit, before := after(t, c.ago)
			x.says(before, pass)
			x.says(commit, c.own...)
			tip := x.hub.Commit("acme/app", "main", map[string]string{"c": "3"})
			x.says(tip, pass)
			x.settled()
			x.must() // says nothing twice
			got, last := x.seen()
			if got != c.want {
				t.Fatalf("%q %+v", got, last)
			}
			own := name == "its own run passed"
			if got == "healthy" && (last.Commit != commit || strings.Contains(last.Reason, "newer commit of the target branch, "+tip[:12]) == own || strings.Contains(last.Link, tip) == own) {
				t.Errorf("%+v", last)
			}
		})
	}
}

func TestANewerCommitWithoutTheMergedOneDoesNotCount(t *testing.T) {
	x, commit, before := after(t, 2*time.Hour)
	pass := check("test", "completed", "success")
	x.says(commit, check("test", "completed", "cancelled"))
	wait := func(what string) {
		t.Helper()
		x.settled()
		if got, last := x.seen(); got != "" {
			t.Fatalf("%s: %q %+v", what, got, last)
		}
	}
	x.says(x.hub.Commit("acme/app", "other", map[string]string{"c": "3"}), pass)
	wait("a commit on another branch")

	x.hub.Git("acme/app", "update-ref", "refs/heads/main", before)
	x.says(x.hub.Commit("acme/app", "main", map[string]string{"d": "4"}), pass)
	wait("a force push took the merge away")

	x.hub.Git("acme/app", "update-ref", "refs/heads/main", commit) // control: the merge is back
	x.says(x.hub.Commit("acme/app", "main", map[string]string{"e": "5"}), pass)
	x.settled()
	if got, _ := x.seen(); got != "healthy" {
		t.Errorf("control: %q", got)
	}
}

func TestANewerCommitThatFailedSaysNothing(t *testing.T) {
	x, commit, _ := after(t, 2*time.Hour)
	x.says(commit, check("test", "completed", "cancelled"))
	tip := x.hub.Commit("acme/app", "main", map[string]string{"c": "3"})
	for _, c := range []map[string]any{check("test", "completed", "failure"), check("test", "in_progress", ""), check("test", "completed", "cancelled")} {
		x.says(tip, c)
		x.settled()
		if got, last := x.seen(); got != "" {
			t.Fatalf("%v: %q %+v", c, got, last)
		}
	}
	x.says(tip, check("test", "completed", "failure"))
	next := x.hub.Commit("acme/app", "main", map[string]string{"d": "4"}) // it stays open until one passes
	x.says(next, check("test", "completed", "success"))
	x.settled()
	if got, last := x.seen(); got != "healthy" || !strings.Contains(last.Reason, next[:12]) {
		t.Errorf("%q %+v", got, last)
	}
}

// A slow check of the newer commit may begin after a fast one passed.
func TestTheChecksOfANewerCommitGetTimeToSettle(t *testing.T) {
	x, commit, _ := after(t, 2*time.Hour)
	pass := check("fast", "completed", "success")
	x.says(commit, check("fast", "completed", "cancelled"))
	wait := func(what string) {
		t.Helper()
		x.must()
		if got, last := x.seen(); got != "" {
			t.Fatalf("%s: %q %+v", what, got, last)
		}
	}
	tip := x.hub.Commit("acme/app", "main", map[string]string{"c": "3"})
	x.says(tip, pass)
	wait("the fast check passed a moment ago")
	x.age(9 * time.Minute)
	wait("the time is not over")

	x.says(tip, pass, check("slow", "completed", "failure"))
	x.age(time.Minute)
	wait("the slow check failed")
	x.says(tip, pass, check("slow", "completed", "success"))
	wait("the time before the failure does not count")

	x.age(10 * time.Minute)
	next := x.hub.Commit("acme/app", "main", map[string]string{"d": "4"})
	x.says(next, pass)
	wait("the time of an older commit does not count")
	x.age(10 * time.Minute)
	x.must()
	if got, last := x.seen(); got != "healthy" || !strings.Contains(last.Reason, next[:12]) {
		t.Errorf("%q %+v", got, last)
	}
}
