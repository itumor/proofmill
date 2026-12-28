package afterwards

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func watch(t *testing.T, b *builtin, merged time.Time, targets ...Target) WatchOut {
	t.Helper()
	b.client, b.retry = http.DefaultClient, time.Millisecond
	if b.now == nil {
		b.now = func() time.Time { return merged.Add(time.Hour) }
	}
	out, err := b.Watch(t.Context(), WatchIn{Repo: "a/b", Commit: strings.Repeat("a", 40), Merged: merged, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestArgoCD(t *testing.T) {
	t.Setenv("ARGO", "tok"+"en")
	app := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(app))
	}))
	defer s.Close()
	target := Target{Kind: "argocd", Ref: s.URL + "/api/v1/applications/shop"}
	for body, want := range map[string]string{
		`{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"},"operationState":{"phase":"Succeeded"}}}`:               "healthy",
		`{"status":{"health":{"status":"Degraded"},"sync":{"status":"Synced"},"operationState":{"phase":"Succeeded"}}}`:              "broken",
		`{"status":{"health":{"status":"Missing"},"sync":{"status":"OutOfSync"}}}`:                                                   "broken",
		`{"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"},"operationState":{"phase":"Failed","message":"x"}}}`: "broken",
		`{"status":{"health":{"status":"Progressing"},"sync":{"status":"Synced"}}}`:                                                  "pending",
		`{"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}}`:                                                   "pending",
		`{"status":{"health":{"status":"Unknown"},"sync":{"status":"Unknown"}}}`:                                                     "pending",
		`{}`:     "pending",
		`<html>`: "pending",
	} {
		app = body
		if out := watch(t, &builtin{argo: "env:ARGO"}, time.Now(), target); out.State != want {
			t.Errorf("%s: %+v", body, out)
		}
	}
	// No access and no server say nothing about the release.
	app = `{"status":{"health":{"status":"Degraded"},"sync":{"status":"Synced"}}}`
	if out := watch(t, &builtin{}, time.Now(), target); out.State != "pending" {
		t.Errorf("without a token: %+v", out)
	}
	// Inside the time to settle, a bad answer waits and a good one is not believed yet.
	early := &builtin{argo: "env:ARGO", settle: time.Hour, now: time.Now}
	if out := watch(t, early, time.Now(), target); out.State != "pending" {
		t.Errorf("before it settled: %+v", out)
	}
	s.Close()
	if out := watch(t, &builtin{argo: "env:ARGO"}, time.Now(), target); out.State != "pending" {
		t.Errorf("server away: %+v", out)
	}
}

// The plans in testdata come from OpenTofu 1.10.7: `tofu show -json` after an apply, and again
// after the file it had made was deleted by hand.
func TestTerraformDrift(t *testing.T) {
	made := time.Date(2026, 12, 28, 17, 4, 32, 0, time.UTC)
	for _, c := range []struct {
		file   string
		merged time.Time
		want   string
		detail string
	}{
		{"tofu-clean.json", made.Add(-time.Minute), "healthy", "no drift"},
		{"tofu-drift.json", made.Add(-time.Minute), "broken", "1 resources differ from the code: local_file.page"},
		{"tofu-drift.json", made.Add(time.Minute), "pending", "older than the merge"},
		{"tofu-clean.json", made.Add(time.Minute), "pending", "older than the merge"},
		{"missing.json", made, "pending", "no such file"},
		{"../signals.go", made, "pending", "no plan in JSON form"},
	} {
		out := watch(t, &builtin{dir: "testdata"}, c.merged, Target{Kind: "terraform_state", Ref: c.file})
		if out.State != c.want || !strings.Contains(out.Signals[0].Detail, c.detail) {
			t.Errorf("%s merged %s: %+v", c.file, c.merged, out)
		}
	}
}

func TestOneBrokenTargetIsEnough(t *testing.T) {
	made := time.Date(2026, 12, 28, 17, 4, 32, 0, time.UTC)
	plan := func(f string) Target { return Target{Kind: "terraform_state", Ref: f} }
	b := &builtin{dir: "testdata"}
	if out := watch(t, b, made.Add(-time.Hour), plan("tofu-clean.json"), plan("tofu-drift.json"), plan("missing.json")); out.State != "broken" {
		t.Errorf("%+v", out)
	}
	if out := watch(t, b, made.Add(-time.Hour), plan("missing.json"), plan("tofu-clean.json")); out.State != "pending" {
		t.Errorf("%+v", out)
	}
}
