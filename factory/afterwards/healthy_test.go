package afterwards

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
)

const (
	healthyApp  = `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced","revision":"REV"},"operationState":{"phase":"Succeeded"}}}`
	degradedApp = `{"status":{"health":{"status":"Degraded"},"sync":{"status":"Synced","revision":"REV"}}}`
)

// argo is an Argo CD that gives the answer in body.
func argo(t *testing.T, body *string) Target {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, *body) }))
	t.Cleanup(s.Close)
	return Target{Kind: "argocd", Ref: s.URL + "/api/v1/applications/shop"}
}

// released is a scene with a merged request and an Argo CD target.
func released(t *testing.T, body *string, settle float64) *scene {
	t.Helper()
	x, _, _ := after(t, time.Hour)
	x.env.Config.Features["after_merge"] = config.Feature{On: true, Settings: map[string]any{
		"settle_minutes": settle, "targets": map[string]any{"acme/app": []Target{argo(t, body)}}}}
	return x
}

// afterMerge runs the command and returns what it printed.
func (x *scene) afterMerge(args ...string) (string, error) {
	x.t.Helper()
	name := filepath.Join(x.t.TempDir(), "out")
	f, err := os.Create(name)
	if err != nil {
		x.t.Fatal(err)
	}
	defer f.Close()
	was := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = was }()
	failed := watchAll(x.t.Context(), x.env, args)
	b, err := os.ReadFile(name)
	if err != nil {
		x.t.Fatal(err)
	}
	return string(b), failed
}

// stored lists the healthy revisions of the job in the log.
func (x *scene) stored() (out []string) {
	x.t.Helper()
	recs, err := x.log.Records()
	if err != nil {
		x.t.Fatal(err)
	}
	for _, r := range recs {
		var d release
		if r.Action != "release.healthy" {
			continue
		}
		if err := json.Unmarshal(r.Detail, &d); err != nil || r.Job != jobName || d.Repo != "acme/app" || !strings.HasSuffix(d.Ref, "/applications/shop") {
			x.t.Errorf("%v %s %s", err, r.Job, r.Detail)
		}
		out = append(out, d.Revision)
	}
	return out
}

func TestAHealthyRevisionIsStored(t *testing.T) {
	body := strings.Replace(healthyApp, "REV", "abc1", 1)
	x := released(t, &body, 24*60) // still settling, so the watch goes on
	if out, err := x.afterMerge(jobName); err != nil || !strings.Contains(out, `"state":"pending"`) {
		t.Fatal(out, err)
	}
	body = strings.Replace(healthyApp, "REV", "abc2", 1)
	if _, err := x.afterMerge(jobName); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(x.stored(), " "); got != "abc1 abc2" {
		t.Errorf("stored %q", got)
	}

	// Only a healthy answer with a usable revision counts.
	t.Setenv("PROOFMILL_TEST_ARGO", "tok"+"en-of-argo")
	target := argo(t, &body)
	var kept int
	b := &builtin{argo: "env:PROOFMILL_TEST_ARGO", record: func(string, string, any) error { kept++; return nil }}
	for _, body = range []string{
		strings.Replace(healthyApp, "REV", "", 1),
		strings.Replace(healthyApp, "REV", `a\u001b[2Jb`, 1),
		strings.Replace(healthyApp, "REV", "token-of-argo", 1),
		strings.Replace(healthyApp, "Synced", "OutOfSync", 1),
		strings.Replace(healthyApp, "Succeeded", "Failed", 1),
		degradedApp,
	} {
		if watch(t, b, time.Now(), target); kept != 0 {
			t.Fatalf("stored from %s", body)
		}
	}

	// Work stops when the log fails.
	body = healthyApp
	full := errors.New("disk full")
	b.record = func(string, string, any) error { return full }
	if _, err := b.Watch(t.Context(), WatchIn{Repo: "a/b", Commit: strings.Repeat("a", 40), Targets: []Target{target}}); !errors.Is(err, full) {
		t.Error(err)
	}
}

func TestAfterMergePrintsTheHealthyRevision(t *testing.T) {
	body := strings.Replace(healthyApp, "REV", "abc1", 1)
	x := released(t, &body, 0)
	const line = "last healthy revision of " + jobName + ": abc1\n"
	out, err := x.afterMerge(jobName)
	if err != nil || !strings.HasPrefix(out, "{") || !strings.Contains(out, `"state":"healthy"`) || !strings.HasSuffix(out, "}\n"+line) {
		t.Fatalf("%q %v", out, err)
	}
	if out, err = x.afterMerge(jobName); err != nil || out != line { // the watch ended
		t.Errorf("%q %v", out, err)
	}
	if out, err = x.afterMerge(); err != nil || out != "" {
		t.Errorf("without a job: %q %v", out, err)
	}
	if got := x.stored(); len(got) != 1 {
		t.Error(got)
	}
	if out, err = x.afterMerge("acme-app-8"); err == nil || strings.Contains(out, "healthy revision") {
		t.Errorf("a job that is not there: %q %v", out, err)
	}
}

func TestAfterMergeKnowsNoHealthyRevision(t *testing.T) {
	body := strings.Replace(degradedApp, "REV", "bad1", 1)
	x := released(t, &body, 24*60)
	pulls := len(x.hub.Pulls["acme/app"])
	out, err := x.afterMerge(jobName)
	if err != nil || !strings.HasSuffix(out, "}\nno healthy revision is known for "+jobName+"\n") {
		t.Fatalf("%q %v", out, err)
	}
	if n := len(x.hub.Pulls["acme/app"]); n != pulls || len(x.stored()) != 0 {
		t.Errorf("%d requests, before %d; stored %v", n, pulls, x.stored())
	}
}
