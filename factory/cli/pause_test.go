package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/waittest"
)

const trips = "  breaker: { on: true, failed_jobs: 2 }\n"

func (d *desk) log() *audit.Log {
	d.t.Helper()
	log, err := audit.Open(audit.File(d.data))
	if err != nil {
		d.t.Fatal(err)
	}
	return log
}

// fails writes the failures of two jobs into the log.
func (d *desk) fails() {
	d.t.Helper()
	for _, job := range []string{"X-1", "X-2"} {
		if _, err := d.log().Append("test", "job.failed", job, map[string]any{}); err != nil {
			d.t.Fatal(err)
		}
	}
}

// logged waits for a record and returns its detail.
func (d *desk) logged(action, job string) (detail string) {
	d.t.Helper()
	waittest.Until(d.t, func() error {
		recs, err := d.log().Records()
		for _, r := range recs {
			if r.Action == action && r.Job == job {
				detail = string(r.Detail)
				return nil
			}
		}
		return errors.Join(err, fmt.Errorf("the log has no %s of %q", action, job))
	})
	return detail
}

// waited ends the wait of the stored pause.
func waited(t *testing.T, data string) {
	t.Helper()
	p, err := control.Paused(data)
	if err != nil || p == nil {
		t.Fatalf("no pause is stored: %v", err)
	}
	p.Until = time.Now().Add(-time.Second)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(data, "part")
	if err := errors.Join(os.WriteFile(part, b, 0o600), os.Rename(part, filepath.Join(data, "paused.json"))); err != nil {
		t.Fatal(err)
	}
}

func TestNoSecondJobStartsDuringATrial(t *testing.T) {
	d := newDesk(t, works+trips)
	d.fails()
	for _, key := range []string{"A", "B", "C"} {
		d.ticket("tickets", key)
	}
	d.begin(true)
	d.logged("breaker.paused", "")
	d.nothing("during the pause")
	waited(t, d.data)
	first := waittest.Receive(t, d.started, "the trial")
	d.ticket("tickets", "D")
	d.nothing("during the trial")
	d.free(first)
	if detail := d.logged("breaker.trial.ended", ""); !strings.Contains(detail, `"wait_minutes":30`) || !strings.Contains(detail, `"job":"`+first+`"`) {
		t.Error("the failed trial does not double the wait:", detail)
	}
	d.nothing("after the failed trial")
	if d.most != 1 {
		t.Error(d.most, "jobs worked at the same time")
	}
}

func TestRunningJobsGoOnDuringAPause(t *testing.T) {
	d := newDesk(t, works+trips)
	d.ticket("tickets", "A")
	d.begin(true)
	d.starts("A", "first")
	d.fails()
	d.ticket("tickets", "B")
	d.logged("breaker.paused", "")
	d.nothing("during the pause")
	d.mu.Lock()
	working := d.working
	d.mu.Unlock()
	if working != 1 {
		t.Error("the pause ended the running job")
	}
	d.free("A")
	if end := d.logged("job.failed", "A"); !strings.Contains(end, "the test wants no plan") {
		t.Error("the running job did not come to its own end:", end)
	}
	d.nothing("after the end of the running job")
}

func TestBreakerThatIsOffPausesNothing(t *testing.T) {
	for name, block := range map[string]string{"no block": "", "off": strings.Replace(trips, "true", "false", 1)} {
		t.Run(name, func(t *testing.T) { // the factory of one has to end before the next one begins
			d := newDesk(t, works+block)
			d.fails()
			d.ticket("tickets", "A")
			d.begin(true)
			d.starts("A", "although jobs failed")
			d.free("A")
			d.logged("job.failed", "A")
			if p, err := control.Paused(d.data); p != nil || err != nil {
				t.Errorf("%v, %v", p, err)
			}
		})
	}
}

// A run without --watch keeps to the pause too, on each route, and doctor tells of it.
func TestARunKeepsToThePause(t *testing.T) {
	d := newDesk(t, strings.Replace(works+trips, "features:\n", other+"features:\n", 1))
	text, err := os.ReadFile(filepath.Join(d.dir, "factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	with := strings.Replace(string(text), "connections:\n", "connections:\n  more: { type: file, path: ./more }\n", 1)
	if err := os.WriteFile(filepath.Join(d.dir, "factory.yaml"), []byte(with), 0o600); err != nil {
		t.Fatal(err)
	}
	d.fails()
	d.ticket("tickets", "A")
	d.ticket("more", "Z")
	p := (*control.Pause)(nil)
	if err := waittest.Receive(t, d.begin(false), "the end of the run"); !errors.As(err, &p) {
		t.Error("the run does not say that the factory is paused:", err)
	}
	d.nothing("during the pause")
	if text, err := examined(t, filepath.Join(d.dir, "factory.yaml"), d.data); err != nil || !strings.Contains(text, "note: the breaker pauses new jobs (failed_jobs 2 of 2 in 60 minutes)") {
		t.Errorf("%v\n%s", err, text)
	}
}

// Only new jobs pause. No route gets a turn then, and the requests of each one are still followed.
func TestOpenRequestsAreFollowedDuringAPause(t *testing.T) {
	old := followEvery
	t.Cleanup(func() { followEvery = old })
	followEvery = time.Millisecond
	head := strings.Repeat("a", 40)
	var merged atomic.Bool
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !strings.Contains(r.URL.Path, "/pulls/"):
			http.NotFound(w, r)
		case merged.Load():
			fmt.Fprintf(w, `{"number":1,"state":"closed","merged":true,"head":{"sha":%q}}`, head)
		default:
			fmt.Fprintf(w, `{"number":1,"state":"open","mergeable":true,"head":{"sha":%q}}`, head)
		}
	}))
	t.Cleanup(forge.Close)
	text := strings.Replace(works+trips, "features:\n", other+"features:\n", 1)
	text = strings.Replace(text, "connections:\n", "connections:\n  more: { type: file, path: ./more }\n", 1)
	d := newDesk(t, strings.Replace(text, "http://127.0.0.1:1", forge.URL, 1))
	d.fails()
	d.begin(true)
	d.logged("breaker.paused", "")
	repos := map[string]string{"R-1": "a/two", "R-2": "a/three"}
	for job, repo := range repos {
		plan := map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": repo}}}}
		result := map[string]any{"result": map[string]any{"requests": []string{forge.URL + "/" + repo + "/pulls/1"}}}
		_, err := d.log().Append("test", "plan", job, plan)
		if _, bad := d.log().Append("test", "job.opened", job, result); errors.Join(err, bad) != nil {
			t.Fatal(err, bad)
		}
	}
	for job := range repos {
		if state := d.logged("request.state", job); !strings.Contains(state, `"state":"open"`) {
			t.Error(job, state)
		}
	}
	merged.Store(true) // a later round of the same pause sees it
	for job := range repos {
		waittest.Until(t, func() error {
			recs, err := d.log().Records()
			for _, r := range recs {
				if r.Action == "request.state" && r.Job == job && strings.Contains(string(r.Detail), `"state":"merged"`) {
					return nil
				}
			}
			return errors.Join(err, fmt.Errorf("nobody saw the merge of %s", job))
		})
	}
	if p, err := control.Paused(d.data); err != nil || p == nil || p.Trial != 0 {
		t.Errorf("control: the factory is not paused: %v, %v", p, err)
	}
}

// The end of the trial decides for the jobs that wait at the gate, and the end of another job does not.
func TestTheGateKnowsItsTrial(t *testing.T) {
	old := glance
	glance = time.Millisecond
	defer func() { glance = old }()
	d := &desk{t: t, data: t.TempDir()}
	guard := &control.Guard{Breaker: control.BreakerOf(map[string]any{"failed_jobs": 2.0}), Log: d.log(), Data: d.data, Who: "test"}
	g := &gate{may: guard.May, breaker: guard}
	ends := func(action, key string) {
		t.Helper()
		if _, err := d.log().Append("test", action, key, map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	if !g.enterFor(t.Context(), "7") {
		t.Fatal(g.closed())
	}
	d.fails()
	if guard.May() == nil {
		t.Fatal("control: no pause")
	}
	waited(t, d.data)
	if in, over := g.tryFor("8"); !in || over {
		t.Fatal("no trial:", g.closed())
	}
	if in, over := g.tryFor("9"); in || over {
		t.Errorf("a second job during the trial: %v, no job starts any more: %v", in, over)
	}
	ends("job.failed", "a-one-7") // from before the pause
	g.leaveFor(t.Context(), "7")
	if in, _ := g.tryFor("9"); in {
		t.Error("the end of another job ends the trial")
	}
	g.leaveFor(t.Context(), "8") // it was answered before, so nothing ran
	next := make(chan bool, 1)
	if in, _ := g.try(); !in { // a job beside the tickets
		t.Fatal("the trial is used up:", g.closed())
	}
	go func() { next <- g.enterFor(t.Context(), "9") }()
	waittest.Never(t, next, 30*time.Millisecond, "a job during the trial")
	ends("job.opened", "bot_a-one-9")
	g.leave()
	if !waittest.Receive(t, next, "the job that waited for the trial") {
		t.Error("the factory does not go on:", g.closed())
	}
}

// Whoever ends the process does not make the wait longer.
func TestACancelledTrialKeepsTheWait(t *testing.T) {
	d := &desk{t: t, data: t.TempDir()}
	guard := &control.Guard{Breaker: control.BreakerOf(map[string]any{"failed_jobs": 2.0}), Log: d.log(), Data: d.data, Who: "test"}
	g := &gate{may: guard.May, breaker: guard}
	d.fails()
	guard.May()
	waited(t, d.data)
	ctx, stop := context.WithCancel(t.Context())
	if !g.enterFor(ctx, "A") {
		t.Fatal(g.closed())
	}
	stop()
	if _, err := d.log().Append("test", "job.failed", "A", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	g.leaveFor(ctx, "A")
	if p, err := control.Paused(d.data); err != nil || p == nil || p.Trial != 0 || p.Wait != 15*time.Minute {
		t.Errorf("%+v, %v", p, err)
	}
}
