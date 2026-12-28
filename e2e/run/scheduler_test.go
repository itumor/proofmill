package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// factory is one installation: a folder with config, tickets and data.
type factory struct {
	dir string
	f   *forge
}

// ticket i asks for the repair of program i.
func ticket(i int, title string, files ...string) string {
	if len(files) == 0 {
		files = []string{program(i)}
	}
	return fmt.Sprintf(`key: T-%d
title: %s
body: 3 times 4 should be 12
author: sample
labels: [factory]
plan:
  scope: Multiply instead of add
  files: [%s]
  risk_class: code
  acceptance_checks:
    - { name: unit test, command: sh test%d.sh }
  expected_result: the test passes
`, i, title, strings.Join(files, ", "), i)
}

func newFactory(t testing.TB, f *forge, forgeURL, repo, command, features, more string) *factory {
	t.Helper()
	cmd, _ := json.Marshal([]string{"sh", "-c", command})
	return configured(t, f, forgeURL, repo, fmt.Sprintf("image: %q, command: %s", worker, cmd), features, more)
}

// configured makes a factory with these sandbox settings.
func configured(t testing.TB, f *forge, forgeURL, repo, sandbox, features, more string) *factory {
	t.Helper()
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	text := fmt.Sprintf(`version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: %q, token: %s }
routes:
  - from: { connection: tickets, labels: [factory] }
    to: { connection: forge, repos: [factory/%s] }
features:
  sandbox: { on: true, provider: docker, %s }
%s%s`, forgeURL, "env:PROOFMILL_E2E_GITEA", repo, sandbox, features, more)
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return &factory{dir, f}
}

func (x *factory) ticket(t testing.TB, i int, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(x.dir, "tickets", fmt.Sprintf("%d.yaml", i)), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

var dockerHost = sync.OnceValue(func() string {
	out, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	return strings.TrimSpace(string(out))
})

// start runs the factory with no variable, login or home folder of this machine.
func (x *factory) start(t testing.TB) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(must(t, binary), "run")
	cmd.Dir = x.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + x.dir, "DOCKER_HOST=" + dockerHost(), "PROOFMILL_E2E_GITEA=" + x.f.token, "PROOFMILL_FAKE_MODEL_KEY=" + fakeKey}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, &out
}

func (x *factory) run(t testing.TB) (string, error) {
	t.Helper()
	cmd, out := x.start(t)
	err := cmd.Wait()
	return out.String(), err
}

// workers lists the containers of this installation in which the worker's command runs.
func (x *factory) workers(t testing.TB) []string {
	id, err := os.ReadFile(filepath.Join(x.dir, "data", "route-1", "sandbox.owner"))
	if err != nil {
		return nil
	}
	out, _ := exec.Command("docker", "ps", "-q", "--filter", "status=running", "--filter", "label=proofmill.owner="+string(id)).Output()
	return strings.Fields(string(out))
}

func (x *factory) rounds(t testing.TB) int {
	b, _ := os.ReadFile(filepath.Join(x.dir, "data", "audit.jsonl"))
	return bytes.Count(b, []byte(`"action":"round"`))
}

// Each worker says that it runs and waits for a sign, so that the test decides when it ends.
func waiting(command string) string {
	return "touch /tmp/running; until [ -e /tmp/go ]; do sleep 0.1; done; " + command
}

func working(ids []string) (n int) {
	for _, id := range ids {
		if exec.Command("docker", "exec", id, "test", "-e", "/tmp/running").Run() == nil {
			n++
		}
	}
	return n
}

// release gives the sign to every worker until ctx ends.
func (x *factory) release(ctx context.Context, t testing.TB) {
	for ctx.Err() == nil {
		for _, id := range x.workers(t) {
			exec.Command("docker", "exec", id, "touch", "/tmp/go").Run()
		}
		time.Sleep(200 * time.Millisecond) // polls Docker, there is no event to wait for
	}
}

const repair = `sed -i 's/+/*/' $(grep -o 'times[0-9]*.sh' ../job/plan.json | head -1)`

func TestCrashWithSixJobs(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 6)
	x := newFactory(t, f, f.url, repo, waiting(repair), "", "limits: { parallel: 6 }\n")
	for i := 1; i <= 6; i++ {
		x.ticket(t, i, ticket(i, "wrong result"))
	}
	cmd, out := x.start(t)
	until(t, func() bool { return working(x.workers(t)) == 6 })
	before := x.workers(t)
	cmd.Process.Kill()
	cmd.Wait()
	if branches, pulls := f.seen(t, repo); len(branches) != 0 || len(pulls) != 0 {
		t.Fatalf("the crash came too late, so the test proves nothing: %v, %s", branches, out)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cmd, out = x.start(t)
	// The old workers may still run for a moment, so only new ones count.
	until(t, func() bool {
		var fresh []string
		for _, id := range x.workers(t) {
			if !slices.Contains(before, id) {
				fresh = append(fresh, id)
			}
		}
		return working(fresh) == 6
	})
	for _, id := range before {
		if exec.Command("docker", "inspect", id).Run() == nil {
			t.Error("a worker of the dead router still exists")
		}
	}
	go x.release(ctx, t)
	err := cmd.Wait()
	for i := 0; err != nil && i < 2; i++ { // a slow forge ends a run with an error, and the next run goes on
		t.Log(out)
		var text string
		text, err = x.run(t)
		out = bytes.NewBufferString(text)
	}
	if err != nil {
		t.Fatal(err, out)
	}
	branches, pulls := f.seen(t, repo)
	if len(branches) != 6 || len(pulls) != 6 {
		t.Errorf("want 6 branches and 6 requests, got %v and %d", branches, len(pulls))
	}
	for i := 1; i <= 6; i++ {
		if got := f.file(t, repo, fmt.Sprintf("proofmill/T-%d", i), program(i)); !strings.Contains(got, "$1 * $2") {
			t.Errorf("branch %d holds %q", i, got)
		}
	}
	// One more run changes nothing.
	if out, err := x.run(t); err != nil {
		t.Error(err, out)
	}
	if b, p := f.seen(t, repo); len(b) != 6 || len(p) != 6 {
		t.Errorf("after one more run: %v and %d requests", b, len(p))
	}
}

// Three tickets for the same file. With the scheduler one worker runs at a time. Without it all
// three do, which also shows that the test can count them.
func TestOneWriterPerArea(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, c := range map[string]struct {
		features string
		most     int
	}{"on": {"", 1}, "off": {"  scheduler: { on: false }\n", 3}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := f.repo(t, 3)
			// The checks run in their own sandbox while the lease is held, so writers mark themselves.
			x := newFactory(t, f, f.url, repo, waiting(repair), c.features, "limits: { parallel: 3 }\n")
			for i := 1; i <= 3; i++ {
				x.ticket(t, i, ticket(i, "wrong result", program(i), "shared/"))
			}
			cmd, out := x.start(t)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			most, finished := 0, false
			deadline := time.Now().Add(80 * time.Second)
			for !finished {
				ids := x.workers(t)
				n := working(ids)
				most = max(most, n)
				if n == c.most { // give the others time to appear before the sign
					time.Sleep(time.Second)
					n = working(x.workers(t))
					most = max(most, n)
					for _, id := range ids {
						exec.Command("docker", "exec", id, "touch", "/tmp/go").Run()
					}
				}
				select {
				case err := <-done:
					finished = true
					if err != nil {
						t.Error(err, out)
					}
				default:
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatal("not finished; most writers:", most)
				}
			}
			if most != c.most {
				t.Errorf("%d writers at the same time, want %d", most, c.most)
			}
			if _, pulls := f.seen(t, repo); len(pulls) != 3 {
				t.Errorf("%d requests\n%s", len(pulls), out)
			}
		})
	}
}

// The forge stops answering at one step, and the router is killed there.
func TestCrashWhilePublishing(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	target, _ := url.Parse(f.url)
	for name, c := range map[string]struct {
		step     string
		branches int
		forget   bool
		want     int
	}{
		"before the push":                 {"/git-receive-pack", 0, false, 1},
		"between push and request":        {"/pulls", 1, false, 1},
		"control: without the saved work": {"/pulls", 1, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var once sync.Once
			reached, over := make(chan struct{}), make(chan struct{})
			pass := httputil.NewSingleHostReverseProxy(target)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, c.step) {
					stopped := false
					once.Do(func() { stopped = true })
					if stopped {
						close(reached)
						<-over
						return
					}
				}
				pass.ServeHTTP(w, r)
			}))
			defer front.Close()
			repo := f.repo(t, 1)
			x := newFactory(t, f, front.URL, repo, repair, "", "")
			x.ticket(t, 1, ticket(1, "wrong result"))
			cmd, out := x.start(t)
			select {
			case <-reached:
			case <-time.After(80 * time.Second):
				cmd.Process.Kill()
				t.Fatal("the job did not get there: ", out)
			}
			cmd.Process.Kill()
			cmd.Wait()
			close(over)
			if b, p := f.seen(t, repo); len(b) != c.branches || len(p) != 0 {
				t.Fatalf("the crash left %v and %d requests", b, len(p))
			}
			if c.forget {
				os.RemoveAll(filepath.Join(x.dir, "data", "route-1", "tickets", "T-1.json.outbox"))
			}
			text, err := x.run(t)
			b, p := f.seen(t, repo)
			if len(p) != c.want || len(b) != 1 || (err == nil) != (c.want == 1) {
				t.Fatalf("%v and %d requests: %v %s", b, len(p), err, text)
			}
			if c.want == 1 && (!strings.Contains(p[0].Body, "unit test: passed") || x.rounds(t) != 1) {
				t.Errorf("the worker ran %d times; %s", x.rounds(t), p[0].Body)
			}
		})
	}
}

func TestEditedTicketIsTriedAgain(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	x := newFactory(t, f, f.url, repo, "sed -i 's/+/*/' times1.sh", "", "limits: { repair_rounds: 0 }\n")
	x.ticket(t, 1, ticket(1, "wrong result", "other.sh"))
	if out, err := x.run(t); err == nil || !strings.Contains(out, "T-1") || x.rounds(t) != 1 {
		t.Fatal(err, out)
	}
	if out, err := x.run(t); err == nil || !strings.Contains(out, "not tried again") || x.rounds(t) != 1 {
		t.Errorf("%d rounds, %v: %s", x.rounds(t), err, out)
	}
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t); err != nil {
		t.Error(err, out)
	}
	if b, p := f.seen(t, repo); len(b) != 1 || len(p) != 1 {
		t.Errorf("%v and %d requests", b, len(p))
	}
}
