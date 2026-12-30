package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

type queued struct {
	t          *testing.T
	file, data string
	config     *config.Config
	log        *audit.Log
	asked      atomic.Int32 // how often somebody asked the forge
}

// queueing makes a project at level auto_now with two repos and an empty log.
func queueing(t *testing.T) *queued {
	t.Helper()
	q := &queued{t: t}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		q.asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(forge.Close)
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	q.file, q.data = filepath.Join(dir, "factory.yaml"), filepath.Join(dir, "data")
	for _, d := range []string{q.data, filepath.Join(dir, "tickets")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	text := `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: "` + forge.URL + `", token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/one, a/two] }
    autonomy: auto_now
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`
	if err := os.WriteFile(q.file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if q.config, err = config.Load(q.file); err != nil {
		t.Fatal(err)
	}
	if q.log, err = audit.Open(audit.File(q.data)); err != nil {
		t.Fatal(err)
	}
	return q
}

func (q *queued) route() string { return autonomy.RouteID(q.config, q.config.Routes[0]) }

func (q *queued) add(action, job string, detail any) {
	q.t.Helper()
	if _, err := q.log.Append("a", action, job, detail); err != nil {
		q.t.Fatal(err)
	}
}

// opened records a request of a job that ended.
func (q *queued) opened(job, repo, id, class string) {
	q.t.Helper()
	level := "auto_now"
	if class == "production_database" {
		level = "propose"
	}
	q.add("autonomy.opened", job, autonomy.Opened{Key: autonomy.Key{Route: q.route(), Class: class}, Level: level, Repo: repo, ID: id,
		Head: "abc", Green: true, Review: "fine", Server: autonomy.Server(q.config, q.config.Routes[0])})
	q.add("job.opened", job, map[string]any{})
}

func (q *queued) held(job, repo, id, why string) {
	q.t.Helper()
	q.add("autonomy.held", job, map[string]any{"route": q.route(), "repo": repo, "id": id, "head": "abc", "why": why})
}

// run returns what the command prints.
func (q *queued) run(args ...string) (string, error) {
	q.t.Helper()
	out, err := os.Create(filepath.Join(q.t.TempDir(), "out"))
	if err != nil {
		q.t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	bad := run(q.t.Context(), append([]string{"--config", q.file, "--data", q.data}, args...), nil)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		q.t.Fatal(err)
	}
	return string(b), bad
}

func TestQueueOrder(t *testing.T) {
	q := queueing(t)
	// Neither the name of the job nor the number of the request gives the order.
	q.opened("shop-9", "a/one", "7", "code")
	q.opened("shop-5", "a/two", "1", "code")
	q.opened("shop-1", "a/one", "3", "production_database")
	q.held("shop-9", "a/one", "7", "the CI is\nnot finished")
	got, err := q.run("autonomy", "--queue")
	want := `a/one on forge
  1  shop-9  request 7  waits: the CI is not finished
  2  shop-1  request 3  waits: class "production_database" always needs a person
a/two on forge
  1  shop-5  request 1  waits: no decision yet, the next look at the forge makes it
`
	if err != nil || got != want {
		t.Errorf("%v, got:\n%s\nwant:\n%s", err, got, want)
	}
}

func TestQueueNothingWaits(t *testing.T) {
	q := queueing(t)
	nothing := "a/one on forge\n  nothing waits\na/two on forge\n  nothing waits\n"
	if got, err := q.run("autonomy", "--queue"); err != nil || got != nothing {
		t.Errorf("an empty log: %v\n%s", err, got)
	}
	q.opened("shop-1", "a/one", "3", "code")
	if got, err := q.run("autonomy", "--queue"); err != nil || got == nothing || strings.Count(got, "nothing waits") != 1 {
		t.Errorf("control: an open request: %v\n%s", err, got)
	}
	q.add("autonomy.outcome", "shop-1", map[string]any{"route": q.route(), "repo": "a/one", "id": "3", "head": "abc", "merged": true})
	if got, err := q.run("autonomy", "--queue"); err != nil || got != nothing {
		t.Errorf("a merged request: %v\n%s", err, got)
	}
	q.data = filepath.Join(q.data, "missing")
	if got, err := q.run("autonomy", "--queue"); err == nil {
		t.Errorf("a wrong data folder looks like an empty queue:\n%s", got)
	}
}

func TestQueueMergesNothing(t *testing.T) {
	q := queueing(t)
	q.opened("shop-1", "a/one", "3", "code")
	q.held("shop-1", "a/one", "3", "the CI is not finished")
	before, err := os.ReadFile(audit.File(q.data))
	if err != nil {
		t.Fatal(err)
	}
	same := func(what string) {
		t.Helper()
		after, err := os.ReadFile(audit.File(q.data))
		if err != nil || string(after) != string(before) {
			t.Errorf("%s: the log changed: %v\n%s", what, err, after)
		}
		if n := q.asked.Load(); n != 0 {
			t.Errorf("%s: the forge was asked %d times", what, n)
		}
		files, err := os.ReadDir(q.data)
		if err != nil || len(files) != 1 {
			t.Errorf("%s: the data folder holds %v, %v", what, files, err)
		}
	}
	for _, args := range [][]string{
		{"autonomy", "--queue"}, {"autonomy", "-queue"}, {"--queue", "autonomy"}, {"--queue=true", "autonomy"},
		{"autonomy", "--queue=true"}, {"autonomy", "-queue=true"}, {"autonomy", "--queue=1"}, {"autonomy", "--role", "viewer", "--queue=true"},
		{"autonomy", "--queue", "--queue=false"}, {"--queue", "autonomy", "--queue=false"}, {"--role", "viewer", "autonomy", "--queue"},
	} {
		if got, err := q.run(args...); err != nil || !strings.Contains(got, "waits: the CI is not finished") {
			t.Errorf("%v: %v\n%s", args, err, got)
		}
		same(strings.Join(args, " "))
	}
	if _, err := q.run("autonomy", "--queue", "extra"); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Error("a word that means nothing is ignored:", err)
	}
	same("an extra word")
	if _, err := q.run("autonomy"); err == nil || q.asked.Load() == 0 {
		t.Error("control: without the flag the command asks the forge:", err)
	}
}

// Each state of a request has its own reason, and a stop does not hide the queue.
func TestQueueReasons(t *testing.T) {
	q := queueing(t)
	q.opened("tried", "a/one", "1", "code")
	q.add("autonomy.merging", "tried", map[string]any{"route": q.route(), "repo": "a/one", "id": "1", "head": "abc"})
	q.opened("refused", "a/one", "2", "code")
	for range 3 {
		q.add("autonomy.merge_failed", "refused", map[string]any{"route": q.route(), "repo": "a/one", "id": "2", "head": "abc"})
	}
	q.opened("pair", "a/one", "3", "code")
	q.opened("pair", "a/two", "4", "code")
	q.add("autonomy.opened", "gone", autonomy.Opened{Key: autonomy.Key{Route: `[{},"forge"]`, Class: "code"}, Level: "auto_now", Repo: "a/one", ID: "5", Head: "abc", Green: true})
	q.add("autonomy.opened", "works", autonomy.Opened{Key: autonomy.Key{Route: q.route(), Class: "code"}, Level: "auto_now", Repo: "a/one", ID: "6", Head: "abc", Green: true})
	q.add("autonomy.opened", "red", autonomy.Opened{Key: autonomy.Key{Route: q.route(), Class: "code"}, Level: "auto_now", Repo: "a/one", ID: "7", Head: "abc", Why: "go: failed"})
	q.add("job.opened", "red", map[string]any{})
	if err := control.Stop(q.data, "a", false); err != nil {
		t.Fatal(err)
	}
	got, err := q.run("autonomy", "--queue")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"tried  request 1  waits: the factory tried to merge it",
		"refused  request 2  waits: the forge refused the merge too often",
		"pair  request 3  waits: the job has 2 requests",
		"gone  request 5  waits: its project has other settings now",
		"works  request 6  waits: its job has not ended",
		"red  request 7  waits: not every check of the factory passed: go: failed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in:\n%s", want, got)
		}
	}
}
