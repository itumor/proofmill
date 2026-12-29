package afterwards

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
)

// after is a scene without targets whose request was merged some time ago.
func after(t *testing.T, ago time.Duration) (x *scene, commit, before string) {
	t.Helper()
	x = newScene(t, "acme/app")
	x.env.Config.Features["after_merge"] = config.Feature{On: true, Settings: map[string]any{"on": true}}
	before = x.hub.Commit("acme/app", "main", map[string]string{"b": "2"}) // so that the merge makes a commit
	p := x.pull(x.urls[0])
	req, _ := http.NewRequest("PUT", x.hub.URL+"/api/v3/repos/acme/app/pulls/8/merge", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+x.hub.Token)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	p.MergedAt = time.Now().Add(-ago).UTC().Format(time.RFC3339)
	x.must() // the merge is news
	return x, p.MergeSHA, before
}

func check(name, status, conclusion string) map[string]any {
	return map[string]any{"name": name, "status": status, "conclusion": conclusion, "output": map[string]any{"title": "2 tests failed", "summary": "sum is wrong"}}
}

func (x *scene) says(commit string, checks ...map[string]any) {
	if x.hub.Checks == nil {
		x.hub.Checks = map[string][]map[string]any{}
	}
	x.hub.Checks[commit] = checks
}

// seen returns the looks at the target branch that the log has.
func (x *scene) seen() (states string, last Seen) {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	var all []string
	for _, r := range recs {
		if state, ok := strings.CutPrefix(r.Action, "after."); ok {
			all, last = append(all, state), Seen{}
			json.Unmarshal(r.Detail, &last)
		} else if r.Action == "revert" || r.Action == "autonomy.revert" {
			all = append(all, r.Action)
		}
	}
	return strings.Join(all, " "), last
}

func TestTheChecksAfterAMerge(t *testing.T) {
	pass, fail := check("test", "completed", "success"), check("test", "completed", "failure")
	for name, c := range map[string]struct {
		ago          time.Duration
		now, before  []map[string]any
		want, reason string
	}{
		"passed a moment ago": {time.Minute, []map[string]any{pass}, nil, "", ""},
		"failed a moment ago": {time.Minute, []map[string]any{fail}, []map[string]any{pass}, "broken", "failed on the target branch"},
		"failed before too":   {time.Hour, []map[string]any{fail}, []map[string]any{fail}, "unclear", "before this merge too"},
		"never any checks":    {8 * 24 * time.Hour, nil, nil, "unchecked", "no check finished"},
		"cancelled for good":  {8 * 24 * time.Hour, []map[string]any{check("test", "completed", "cancelled")}, nil, "unchecked", "no check finished"},
		"never done":          {8 * 24 * time.Hour, []map[string]any{check("test", "queued", "")}, nil, "unchecked", "did not finish"},
		"old and good":        {80 * 24 * time.Hour, []map[string]any{pass}, nil, "healthy", ""},
	} {
		t.Run(name, func(t *testing.T) {
			x, commit, before := after(t, c.ago)
			x.says(commit, c.now...)
			x.says(before, c.before...)
			x.must()
			x.must() // says nothing twice
			got, last := x.seen()
			if got != c.want || !strings.Contains(last.Reason, c.reason) {
				t.Fatalf("%q %+v", got, last)
			}
			if c.want == "broken" && (last.Commit != commit || last.Before != "passed" || !strings.Contains(last.Log, "sum is wrong") || !strings.Contains(last.Link, commit)) {
				t.Errorf("%+v", last)
			}
		})
	}
}

// Missing, running and cancelled checks are no answer yet.
func TestTheWatchWaits(t *testing.T) {
	x, commit, _ := after(t, time.Hour)
	for _, checks := range [][]map[string]any{nil, {check("test", "in_progress", "")}, {check("test", "completed", "cancelled")}} {
		x.says(commit, checks...)
		x.must()
		if got, _ := x.seen(); got != "" {
			t.Fatalf("%v: %s", checks, got)
		}
	}
	x.says(commit, check("test", "completed", "success"))
	x.must()
	if got, _ := x.seen(); got != "healthy" {
		t.Error(got)
	}
}

// A rerun that passes heals the result, and then nobody is asked any more.
func TestGoodEndsTheWatch(t *testing.T) {
	x, commit, _ := after(t, time.Hour)
	x.says(commit, check("test", "completed", "failure"))
	x.must()
	x.says(commit, check("test", "in_progress", ""))
	x.must()
	x.says(commit, check("test", "completed", "success"))
	x.must()
	calls := len(x.hub.Calls)
	x.says(commit, check("test", "completed", "failure"))
	x.must()
	if got, _ := x.seen(); got != "broken healthy" || len(x.hub.Calls) != calls {
		t.Errorf("%q, then asked %v", got, x.hub.Calls[calls:])
	}
}

func TestWhoIsNotFollowed(t *testing.T) {
	x, commit, _ := after(t, time.Hour)
	x.must() // no checks yet, and the question is remembered
	x.says(commit, check("test", "completed", "failure"))
	on := x.env.Config.Features["after_merge"]
	quiet := func(name string, f config.Feature, age time.Duration) {
		t.Helper()
		x.env.Config.Features["after_merge"] = f
		calls := len(x.hub.Calls)
		if err := x.look(Options{Age: age}); err != nil {
			t.Fatal(name, err)
		}
		if got, _ := x.seen(); got != "" || len(x.hub.Calls) != calls {
			t.Errorf("%s: %q, asked %v", name, got, x.hub.Calls[calls:])
		}
	}
	quiet("switched off", config.Feature{}, 0)
	quiet("own program", config.Feature{On: true, Settings: map[string]any{"provider": "exec:/bin/false"}}, 0)
	quiet("with targets", config.Feature{On: true, Settings: map[string]any{"targets": map[string]any{"acme/app": []any{map[string]any{"kind": "pipeline", "ref": "main"}}}}}, 0)
	quiet("young answer", on, time.Hour)
	x.must() // control
	if got, _ := x.seen(); got != "broken" {
		t.Error("control:", got)
	}
}

// The log of a check can hold anything, and the audit log keeps it for good.
func TestASecretInTheLogOfACheck(t *testing.T) {
	x, commit, _ := after(t, time.Hour)
	bad := check("test", "completed", "failure")
	bad["output"] = map[string]any{"title": "x", "summary": "key AKIA" + "ABCDEFGHIJKLMNOP"}
	x.says(commit, bad)
	x.must()
	if got, last := x.seen(); got != "broken" || strings.Contains(last.Log, "AKIA") || !strings.Contains(last.Log, "withheld") {
		t.Errorf("%q %+v", got, last)
	}
}

// Checks that cannot be read are no news, and after a week the job says why nobody knows.
func TestChecksThatCannotBeRead(t *testing.T) {
	x, commit, _ := after(t, time.Hour)
	x.hub.Refused = map[string]int{"GET /repos/acme/app/commits/" + commit + "/check-runs": 403}
	if err := x.look(Options{}); err == nil {
		t.Error("the refusal was not told")
	}
	if got, _ := x.seen(); got != "" {
		t.Error(got)
	}
	x, commit, _ = after(t, 8*24*time.Hour)
	x.hub.Refused = map[string]int{"GET /repos/acme/app/commits/" + commit + "/check-runs": 403}
	x.must()
	if got, last := x.seen(); got != "unchecked" || !strings.Contains(last.Reason, "403") {
		t.Errorf("%q %+v", got, last)
	}

	x, commit, _ = after(t, 8*24*time.Hour) // a forge that is away says nothing about the checks
	x.hub.Refused = map[string]int{"GET /repos/acme/app/commits/" + commit + "/check-runs": 503}
	if err := x.look(Options{}); err == nil {
		t.Error("the outage was not told")
	}
	if got, _ := x.seen(); got != "" {
		t.Error(got)
	}
}
