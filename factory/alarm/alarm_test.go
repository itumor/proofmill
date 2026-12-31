package alarm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/internal/waittest"
)

var begin = time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)

// hook is a webhook that keeps what it got.
type hook struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	status int
}

func listen(t *testing.T) *hook {
	t.Helper()
	h := &hook{status: http.StatusOK}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.status == http.StatusOK {
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("%s with the type %q", r.Method, r.Header.Get("Content-Type"))
			}
			h.bodies = append(h.bodies, string(b))
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(h.status)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *hook) answer(status int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = status
}

// got returns the texts since the last call.
func (h *hook) got(t *testing.T) []string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, b := range h.bodies {
		var m map[string]string
		if err := json.Unmarshal([]byte(b), &m); err != nil || len(m) != 1 || m["text"] == "" {
			t.Errorf("not one text field: %s, %v", b, err)
		}
		out = append(out, m["text"])
	}
	h.bodies = nil
	return out
}

func open(t *testing.T, data, address string) *Alarm {
	t.Helper()
	a, err := New(data, address)
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	return a
}

func waiting(key string) *results.Job {
	return &results.Job{Key: key, Project: "Shop", Outcome: results.Waiting, Step: "Approval"}
}

func tell(t *testing.T, a *Alarm, now time.Time, jobs ...*results.Job) {
	t.Helper()
	if err := a.Tell(t.Context(), jobs, now); err != nil {
		t.Fatal(err)
	}
}

func TestAReasonIsToldOnceAndAgainAfterADay(t *testing.T) {
	h := listen(t)
	a := open(t, t.TempDir(), h.URL)
	one := waiting("a-app-1")
	expect := func(what string, want ...string) {
		t.Helper()
		got := h.got(t)
		if len(got) != len(want) {
			t.Fatalf("%s: %q", what, got)
		}
		for i := range want {
			if !strings.Contains(got[i], want[i]) {
				t.Errorf("%s: %q does not say %q", what, got[i], want[i])
			}
		}
	}
	tell(t, a, begin, one)
	expect("a new reason", "job a-app-1 of the project Shop needs a person: waiting for a person at the station Approval")
	tell(t, a, begin.Add(time.Minute), one)
	tell(t, a, begin.Add(24*time.Hour-time.Second), one)
	expect("the same reason")
	tell(t, a, begin.Add(24*time.Hour), one)
	expect("after 24 hours", "a-app-1 of the project Shop still needs a person")
	tell(t, a, begin.Add(25*time.Hour), one)
	expect("the hour after that")

	failed := &results.Job{Key: "a-app-1", Project: "Shop", Outcome: results.Stopped, Step: "Checks"}
	tell(t, a, begin.Add(26*time.Hour), failed, waiting("a-app-2"))
	expect("another reason and another job", "stopped at the station Checks", "a-app-2")
	tell(t, a, begin.Add(27*time.Hour)) // the job runs once more
	tell(t, a, begin.Add(28*time.Hour), failed)
	expect("a job that fails again in the next round")

	tell(t, a, begin.Add(80*time.Hour))
	if len(a.told) != 0 {
		t.Errorf("old reasons stay: %v", a.told)
	}
}

func TestARestartRepeatsNothing(t *testing.T) {
	h, data := listen(t), t.TempDir()
	tell(t, open(t, data, h.URL), begin, waiting("a-app-1"))
	if n := len(h.got(t)); n != 1 {
		t.Fatal(n, "messages")
	}
	tell(t, open(t, data, h.URL), begin.Add(time.Hour), waiting("a-app-1"))
	if got := h.got(t); len(got) != 0 {
		t.Errorf("told again after a restart: %q", got)
	}
	tell(t, open(t, data, h.URL), begin.Add(24*time.Hour), waiting("a-app-1"))
	if n := len(h.got(t)); n != 1 {
		t.Error(n, "messages after a day")
	}

	if err := os.WriteFile(filepath.Join(data, "alarm.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(data, h.URL)
	if a == nil || err == nil {
		t.Fatal("a broken memory:", a, err)
	}
	tell(t, a, begin.Add(25*time.Hour), waiting("a-app-1"))
	if n := len(h.got(t)); n != 1 {
		t.Error(n, "messages with a broken memory")
	}
}

func TestADeadServerStopsNoJob(t *testing.T) {
	h := listen(t)
	a := open(t, t.TempDir(), h.URL)
	jobs := []*results.Job{waiting("a-app-1"), waiting("a-app-2")}
	for _, status := range []int{http.StatusInternalServerError, http.StatusNotFound, http.StatusFound} {
		h.answer(status)
		if err := a.Tell(t.Context(), jobs, begin); err == nil {
			t.Error("no error for the status", status)
		}
	}
	h.answer(http.StatusOK)
	tell(t, a, begin.Add(time.Minute), jobs...)
	if n := len(h.got(t)); n != 2 {
		t.Error(n, "messages when the server is back")
	}

	// A server that takes the message and never answers.
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer silent.Close()
	defer close(release)
	b := open(t, t.TempDir(), silent.URL)
	b.client.Timeout = 20 * time.Millisecond
	if err := b.Tell(t.Context(), jobs, begin); err == nil || !strings.Contains(err.Error(), "in time") {
		t.Error("a silent server:", err)
	}

	// Watch goes on after each failure, also when the look itself breaks, says the same once, and ends with ctx.
	h.Close()
	c := open(t, t.TempDir(), h.URL)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	looks, said, over := make(chan int), make(chan error, 10), make(chan struct{})
	go func() {
		defer close(over)
		n := 0
		c.Watch(ctx, time.Millisecond, func(time.Time) ([]*results.Job, error) {
			n++
			select {
			case looks <- n:
			case <-ctx.Done():
			}
			if n == 4 {
				panic("a job that nobody thought of")
			}
			return jobs, nil
		}, func(err error) { said <- err })
	}()
	for range 5 {
		waittest.Receive(t, looks, "a look after a failure")
	}
	stop()
	waittest.Receive(t, over, "the end of the alarm")
	if len(said) != 2 { // the dead server, and the look that broke off
		t.Error(len(said), "lines")
	}
}

func TestNoMessageHoldsForeignText(t *testing.T) {
	h := listen(t)
	c := &config.Config{Connections: map[string]config.Connection{"gh": {Type: "github", Path: "a/app"}}}
	r := config.Route{Name: "Shop"}
	r.From.Connection, r.To.Connection, r.To.Repos = "gh", "gh", []string{"a/app"}
	c.Routes = []config.Route{r}

	const foreign = "FOREIGN"
	const plan = `plan {"ticket":{"title":"FOREIGN title","body":"FOREIGN body"},"plan":{"scope":"FOREIGN scope","changes":[{"repo":"a/app"}]}}`
	const link = "https://forge.example/a/app/pull/FOREIGN"
	var recs []audit.Record
	for key, lines := range map[string][]string{
		"a-app-1": {plan, `approval.wanted {"reason":"FOREIGN"}`},
		"a-app-2": {plan, `gate.plan {"allow":true}`, `recover {"step":"build","cause":"FOREIGN","last_step":"FOREIGN step"}`,
			`job.failed {"result":{"reason":"refused: check \"FOREIGN\" failed with exit code 1: FOREIGN output"}}`},
		"a-app-3": {plan, `job.refused {"result":{"reason":"refused: check \"plan of FOREIGN: x\" failed"}}`},
		"a-app-4": {`job.waiting {"result":{"reason":"waits for FOREIGN"}}`},
		"a-app-5": {plan, `job.opened {"result":{"requests":["` + link + `"]}}`,
			`request.state {"repo":"a/app","url":"` + link + `","state":"merged","merged_at":"2027-01-04T08:00:00Z"}`,
			`after.broken {"repo":"a/app","reason":"FOREIGN","log":"FOREIGN","link":"https://FOREIGN.example"}`},
	} {
		for i, l := range append([]string{`gate.start {"allow":true}`}, lines...) {
			action, detail, _ := strings.Cut(l, " ")
			recs = append(recs, audit.Record{At: begin.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano), Action: action, Job: key, Detail: json.RawMessage(detail)})
		}
	}
	now := begin.Add(time.Hour)
	jobs := results.Need(results.Of(recs, c, now), now, results.Recent)
	if b, _ := json.Marshal(jobs); len(jobs) != 5 || strings.Count(string(b), foreign) < 5 {
		t.Fatalf("control: %d jobs, %s", len(jobs), b)
	}
	// Every other field that a later version may fill.
	jobs = append(jobs, &results.Job{Key: "a-app-6", Project: "Shop", Outcome: results.Stopped, Note: foreign, Reason: foreign, LastStep: foreign, Next: foreign,
		Link: foreign, Repair: foreign, Revert: foreign, Requests: []string{foreign}, Cause: &results.Cause{Group: foreign, Text: foreign, Next: foreign}})
	data := t.TempDir()
	tell(t, open(t, data, h.URL), now, jobs...)
	got := h.got(t)
	if len(got) != len(jobs) {
		t.Fatalf("%d messages for %d jobs", len(got), len(jobs))
	}
	for _, m := range got {
		if strings.Contains(m, foreign) || !strings.Contains(m, "job a-app-") || !strings.Contains(m, "project Shop") {
			t.Errorf("%q", m)
		}
	}
	if b, err := os.ReadFile(filepath.Join(data, "alarm.json")); err != nil || strings.Contains(string(b), foreign) {
		t.Errorf("the file: %s, %v", b, err)
	}

	odd := text(&results.Job{Key: "<!channel>\n[x](https://a.example)" + strings.Repeat("y", 500), Project: "`P` & *Q*", Outcome: results.Stopped}, false)
	if strings.ContainsAny(odd, "<>[]!&*`\n") || strings.Contains(odd, "://") || len(odd) > 400 {
		t.Errorf("a name works as a format: %q", odd)
	}
}

func TestNoErrorShowsTheAddress(t *testing.T) {
	const secret = "T0PSECRET"
	h := listen(t)
	silent := func(a *Alarm) { a.client.Timeout = time.Nanosecond }
	for name, c := range map[string]struct {
		address string
		status  int
		change  func(*Alarm)
	}{
		"a bad status":      {h.URL + "/" + secret, http.StatusForbidden, nil},
		"another place":     {h.URL + "/" + secret, http.StatusTemporaryRedirect, nil},
		"no time":           {h.URL + "/" + secret, http.StatusOK, silent},
		"nobody listens":    {"http://127.0.0.1:1/" + secret, 0, nil},
		"no such host":      {"http://" + secret + ".invalid/" + secret, 0, nil},
		"a password inside": {"http://me:" + secret + "@127.0.0.1:1/", 0, nil},
	} {
		h.answer(c.status)
		a := open(t, t.TempDir(), c.address)
		if c.change != nil {
			c.change(a)
		}
		err := a.Tell(t.Context(), []*results.Job{waiting("a-app-1")}, begin)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		for e := err; e != nil; e = errors.Unwrap(e) {
			if s := strings.ToLower(e.Error()); strings.Contains(s, strings.ToLower(secret)) || strings.Contains(s, "127.0.0.1") {
				t.Errorf("%s: %v", name, e)
			}
		}
	}
	for _, address := range []string{secret, "ftp://" + secret, "https://", "http://a b/" + secret, "https://x/%zz" + secret, "://" + secret} {
		a, err := New(t.TempDir(), address)
		if a != nil || err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), Variable) {
			t.Errorf("%q: %v, %v", address, a, err)
		}
	}
	if a, err := New(t.TempDir(), " "); a != nil || err != nil {
		t.Error("not set:", a, err)
	}
}
