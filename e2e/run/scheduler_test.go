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
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// factory is one installation: a folder with config, tickets and data.
type factory struct {
	dir string
	f   *forge
}

// hang ends a test that will never end. A job with three models needed three minutes on a very busy machine.
const hang = 6 * time.Minute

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
	os.Mkdir(filepath.Join(dir, "tmp"), 0o700)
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

// start runs the factory with no variable, login or home folder of this machine. A program in the
// folder bin of the factory wins over the one of this machine.
func (x *factory) start(t testing.TB, flags ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(must(t, binary), append(flags, "run")...)
	cmd.Dir = x.dir
	cmd.Env = []string{"PATH=" + filepath.Join(x.dir, "bin") + ":" + os.Getenv("PATH"), "HOME=" + x.dir, "TMPDIR=" + filepath.Join(x.dir, "tmp"), "DOCKER_HOST=" + dockerHost(), "PROOFMILL_E2E_GITEA=" + x.f.token, "PROOFMILL_FAKE_MODEL_KEY=" + fakeKey}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd, &out
}

func (x *factory) run(t testing.TB, flags ...string) (string, error) {
	t.Helper()
	cmd, out := x.start(t, flags...)
	limit := time.AfterFunc(hang, func() { cmd.Process.Kill() })
	defer limit.Stop()
	err := cmd.Wait()
	if !limit.Stop() { // it was killed: the audit log says how far it came
		fmt.Fprintln(out, "KILLED after", hang)
		logs, _ := filepath.Glob(filepath.Join(x.dir, "data", "audit*"))
		for _, l := range logs {
			b, _ := os.ReadFile(l)
			fmt.Fprintf(out, "%s:\n%s\n", l, b)
		}
	}
	return out.String(), err
}

// workers lists the containers of this installation in which the worker's command runs.
func (x *factory) workers(t testing.TB) []string {
	owners, _ := filepath.Glob(filepath.Join(x.dir, "data", "route-*", "sandbox.owner"))
	if len(owners) == 0 {
		return nil
	}
	id, err := os.ReadFile(owners[0])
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
			deadline := time.Now().Add(hang)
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

// held stands before the forge and holds the first POST to step for ever, after the forge got it or
// before. The router can then be killed at exactly that point.
func held(t *testing.T, f *forge, step string, after bool) (front string, reached chan struct{}) {
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	var once sync.Once
	reached, over := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hold := false
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, step) {
			once.Do(func() { hold = true })
		}
		if hold && !after {
			close(reached)
			<-over
			return
		}
		if hold {
			w = httptest.NewRecorder()
		}
		pass.ServeHTTP(w, r)
		if hold {
			close(reached)
			<-over
		}
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(over) })
	return s.URL, reached
}

// killAt runs the factory and kills it at one moment. The next run starts in a later second.
func (x *factory) killAt(t *testing.T, reached chan struct{}) {
	t.Helper()
	cmd, out := x.start(t)
	select {
	case <-reached:
	case <-time.After(hang):
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal("the job did not get there: ", out)
	}
	cmd.Process.Kill()
	cmd.Wait()
	// In the same second, a run that does the work again makes the same commit, and then every push fits,
	// also one of a router that forgot the work of the dead run.
	dead := time.Now().Unix()
	until(t, func() bool { return time.Now().Unix() > dead })
}

// The forge stops answering at one step, and the router is killed there.
func TestCrashWhilePublishing(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for name, c := range map[string]struct {
		step            string
		after           bool
		branches, pulls int
		forget          bool
		want            int
	}{
		"before the push":                 {"/git-receive-pack", false, 0, 0, false, 1},
		"between push and request":        {"/pulls", false, 1, 0, false, 1},
		"after the request":               {"/pulls", true, 1, 1, false, 1},
		"control: without the saved work": {"/pulls", false, 1, 0, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front, reached := held(t, f, c.step, c.after)
			repo := f.repo(t, 1)
			x := newFactory(t, f, front, repo, repair, "", "")
			x.ticket(t, 1, ticket(1, "wrong result"))
			x.killAt(t, reached)
			if b, p := f.seen(t, repo); len(b) != c.branches || len(p) != c.pulls {
				t.Fatalf("the crash left %v and %d requests", b, len(p))
			}
			if c.forget {
				boxes, _ := filepath.Glob(filepath.Join(x.dir, "data", "route-*", "tickets", "*.outbox"))
				if len(boxes) != 1 {
					t.Fatal(boxes)
				}
				os.RemoveAll(boxes[0])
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

// The ticket changes while its finished work waits for the request. The new text counts.
func TestEditAfterCrash(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	front, reached := held(t, f, "/pulls", false)
	repo := f.repo(t, 2)
	x := newFactory(t, f, front, repo, repair, "", "")
	x.ticket(t, 1, ticket(1, "old title"))
	x.killAt(t, reached)
	x.ticket(t, 1, strings.NewReplacer("key: T-2", "key: T-1", "Multiply instead of add", "Only the second program").Replace(ticket(2, "new title")))
	out, err := x.run(t)
	b, p := f.seen(t, repo)
	if err != nil || len(b) != 1 || len(p) != 1 {
		t.Fatalf("%v and %d requests: %v %s", b, len(p), err, out)
	}
	if !strings.Contains(p[0].Body, "Only the second program") {
		t.Error("the request shows the old text:", p[0].Body)
	}
	one, two := f.file(t, repo, "proofmill/T-1", program(1)), f.file(t, repo, "proofmill/T-1", program(2))
	if strings.Contains(one, "$1 * $2") || !strings.Contains(two, "$1 * $2") {
		t.Errorf("the branch holds the old change: %q %q", one, two)
	}
}

// The ticket changes again and again while the forge fails at another step each time. In the end there
// is one request with the last text, and no outage costs more work.
func TestManyEditsAndOutages(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	var down atomic.Value // the step that fails
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if step := down.Load().(string); step != "" && strings.Contains(r.Method+" "+r.URL.String(), step) {
			w.WriteHeader(503)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	defer front.Close()
	repo := f.repo(t, 1)
	x := newFactory(t, f, front.URL, repo, repair, "", "")
	for i, c := range []struct {
		step string
		runs int
	}{
		{"POST /api/v1/repos/factory/" + repo + "/pulls", 1}, // the branch is there, the request is not
		{"git-receive-pack", 4},                              // neither the commit of this text nor a request
		{"git-receive-pack", 1},
		{"", 1},
	} {
		down.Store(c.step)
		x.ticket(t, 1, ticket(1, fmt.Sprintf("text %d", i)))
		for range c.runs {
			if out, err := x.run(t); (err == nil) != (c.step == "") {
				t.Fatalf("text %d: %v %s", i, err, out)
			}
		}
		if x.rounds(t) != i+1 {
			t.Errorf("text %d: the worker ran %d times", i, x.rounds(t))
		}
	}
	b, p := f.seen(t, repo)
	if len(b) != 1 || len(p) != 1 || !strings.Contains(p[0].Title, "text 3") {
		t.Fatalf("%v and %d requests: %+v", b, len(p), p)
	}
	if got := f.file(t, repo, "proofmill/T-1", program(1)); !strings.Contains(got, "$1 * $2") {
		t.Errorf("the branch holds %q", got)
	}
}

// After a crash somebody else may have used the time: with the open request, or with the branch.
func TestCrashAndOtherPeople(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	t.Run("an edit gives no second request", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", true)
		repo := f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "old title"))
		x.killAt(t, reached)
		x.ticket(t, 1, ticket(1, "new title"))
		out, err := x.run(t)
		if _, p := f.seen(t, repo); err != nil || len(p) != 1 || !strings.Contains(p[0].Title, "old title") || x.rounds(t) != 1 {
			t.Errorf("%d requests, %d rounds: %v %s", len(p), x.rounds(t), err, out)
		}
	})
	t.Run("a new route takes nothing away", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", false)
		repo, other := f.repo(t, 1), f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "wrong result"))
		x.killAt(t, reached)
		file := filepath.Join(x.dir, "factory.yaml")
		text, _ := os.ReadFile(file)
		first := "routes:\n  - from: { connection: tickets, labels: [nothing] }\n    to: { connection: forge, repos: [factory/" + other + "] }\n"
		os.WriteFile(file, []byte(strings.Replace(string(text), "routes:\n", first, 1)), 0o600)
		out, err := x.run(t)
		if _, p := f.seen(t, repo); err != nil || len(p) != 1 || x.rounds(t) != 1 {
			t.Errorf("%d requests, %d rounds: %v %s", len(p), x.rounds(t), err, out)
		}
	})
	// Somebody changes the route between the crash and the next run. The branch is on the forge already.
	for name, change := range map[string]func(string, string) string{
		"other labels": func(s, _ string) string {
			return strings.Replace(s, "connection: tickets, labels: [factory]", "connection: tickets", 1)
		},
		"another name of a connection": func(s, _ string) string {
			return strings.ReplaceAll(strings.ReplaceAll(s, "connection: forge", "connection: home"), "\n  forge:", "\n  home:")
		},
		"one more repo": func(s, more string) string {
			return strings.Replace(s, "] }\nfeatures:", ", factory/"+more+"] }\nfeatures:", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front, reached := held(t, f, "/pulls", false)
			repo, more := f.repo(t, 1), f.repo(t, 1)
			x := newFactory(t, f, front, repo, repair, "", "")
			x.ticket(t, 1, ticket(1, "wrong result"))
			x.killAt(t, reached)
			file := filepath.Join(x.dir, "factory.yaml")
			text, _ := os.ReadFile(file)
			next := change(string(text), more)
			if next == string(text) {
				t.Fatal("the config did not change:", next)
			}
			os.WriteFile(file, []byte(next), 0o600)
			out, err := x.run(t)
			if _, p := f.seen(t, repo); err != nil || len(p) != 1 {
				t.Errorf("%d requests: %v %s", len(p), err, out)
			}
		})
	}
	t.Run("a commit of a person stays", func(t *testing.T) {
		t.Parallel()
		front, reached := held(t, f, "/pulls", false)
		repo := f.repo(t, 1)
		x := newFactory(t, f, front, repo, repair, "", "")
		x.ticket(t, 1, ticket(1, "old title"))
		x.killAt(t, reached)
		f.api(t, "POST", "/repos/factory/"+repo+"/contents/person.txt", map[string]any{"branch": "proofmill/T-1", "content": "bWluZQ==", "message": "mine"}, nil)
		x.ticket(t, 1, ticket(1, "new title"))
		out, err := x.run(t)
		if _, p := f.seen(t, repo); err == nil || len(p) != 0 {
			t.Errorf("%d requests: %v %s", len(p), err, out)
		}
		if got := f.file(t, repo, "proofmill/T-1", "person.txt"); got != "mine" {
			t.Errorf("the commit of the person is gone: %q", got)
		}
	})
}

// The router dies twice: the second time after it put the new commit behind the old one.
func TestCrashAfterEditAfterCrash(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	reached, over := make(chan struct{}), make(chan struct{})
	var left atomic.Int32
	left.Store(2)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls") && left.Add(-1) >= 0 {
			reached <- struct{}{}
			<-over
			return
		}
		pass.ServeHTTP(w, r)
	}))
	defer front.Close()
	defer close(over)
	repo := f.repo(t, 1)
	x := newFactory(t, f, front.URL, repo, repair, "", "")
	x.ticket(t, 1, ticket(1, "old title"))
	x.killAt(t, reached)
	x.ticket(t, 1, ticket(1, "new title"))
	x.killAt(t, reached)
	out, err := x.run(t)
	if _, p := f.seen(t, repo); err != nil || len(p) != 1 || !strings.Contains(p[0].Title, "new title") || x.rounds(t) != 2 {
		t.Errorf("%d requests, %d rounds: %v %s", len(p), x.rounds(t), err, out)
	}
}

// The router dies when the request is open. The next run does not hide what the CI says about it.
// With tries left, the next run repairs what the killed one could not, on the same request.
func TestARepairAfterACrash(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	f.ciFile(t, repo)
	var pushes atomic.Int32
	reached, over := make(chan struct{}), make(chan struct{})
	front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
		switch {
		case opening(r):
			f.reports(t, repo, "failure", r)
			pass.ServeHTTP(httptest.NewRecorder(), r)
			close(reached)
			<-over
		case pushing(r) && pushes.Add(1) == 2:
			pass.ServeHTTP(w, r)
			f.status(t, repo, "success")
		default:
			return false
		}
		return true
	})
	t.Cleanup(func() { close(over) })
	x := newFactory(t, f, front, repo, marking, "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	x.killAt(t, reached)
	out, err := x.run(t)
	lines := strings.Count(f.file(t, repo, "proofmill/T-1", program(1)), "# again")
	if _, p := f.seen(t, repo); err != nil || len(p) != 1 || p[0].State != "open" || x.rounds(t) != 2 || lines != 2 {
		t.Errorf("%v %s: %d requests, %d rounds, %d lines", err, out, len(p), x.rounds(t), lines)
	}
}

func TestCIAfterCrash(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	for state, ok := range map[string]bool{"failure": false, "success": true} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			front, reached := held(t, f, "/pulls", true)
			repo := f.repo(t, 1)
			if c := f.api(t, "POST", "/repos/factory/"+repo+"/contents/.drone.yml", map[string]any{"branch": "main", "content": "e30=", "message": "ci"}, nil); c != 201 {
				t.Fatal("CI file:", c)
			}
			x := newFactory(t, f, front, repo, repair, "", "limits: { repair_rounds: 0 }\n") // nothing repairs the CI here
			x.ticket(t, 1, ticket(1, "wrong result"))
			x.killAt(t, reached)
			var b struct{ Commit struct{ ID string } }
			f.api(t, "GET", "/repos/factory/"+repo+"/branches/proofmill%2FT-1", nil, &b)
			if c := f.api(t, "POST", "/repos/factory/"+repo+"/statuses/"+b.Commit.ID, map[string]any{"state": state, "context": "ci/build"}, nil); c != 201 {
				t.Fatal("status:", c)
			}
			out, err := x.run(t)
			if (err == nil) != ok || strings.Contains(out, "CI of") == ok {
				t.Errorf("%v %s", err, out)
			}
			if _, p := f.seen(t, repo); len(p) != 1 || p[0].State != "open" || x.rounds(t) != 1 {
				t.Errorf("%+v, %d rounds", p, x.rounds(t))
			}
		})
	}
}

// Without its forge a run does nothing, and it says so.
func TestForgeAway(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	var up atomic.Bool
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.WriteHeader(503)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	defer front.Close()
	repo := f.repo(t, 1)
	x := newFactory(t, f, front.URL, repo, repair, "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t); err == nil || !strings.Contains(out, "503") {
		t.Errorf("a run without a forge ended well: %v %s", err, out)
	}
	up.Store(true)
	if out, err := x.run(t); err != nil {
		t.Error(err, out)
	}
	if _, p := f.seen(t, repo); len(p) != 1 {
		t.Error(len(p), "requests")
	}
}

// A forge that is away for longer than the number of tries does not end a ticket.
func TestForgeOutage(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	target, _ := url.Parse(f.url)
	pass := httputil.NewSingleHostReverseProxy(target)
	var up atomic.Bool
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() && strings.Contains(r.URL.String(), "git-upload-pack") {
			w.WriteHeader(503)
			return
		}
		pass.ServeHTTP(w, r)
	}))
	defer front.Close()
	repo := f.repo(t, 1)
	x := newFactory(t, f, front.URL, repo, repair, "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	for range 4 {
		if out, err := x.run(t); err == nil || !strings.Contains(out, "503") {
			t.Fatal(err, out)
		}
	}
	up.Store(true)
	if out, err := x.run(t); err != nil {
		t.Error(err, out)
	}
	if _, p := f.seen(t, repo); len(p) != 1 {
		t.Error(len(p), "requests")
	}
}

// A second router on the same data folder does nothing, a stopped job has no result, and a refusal
// because of the caller is not remembered.
func TestSecondRouterStopAndRole(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	x := newFactory(t, f, f.url, repo, waiting(repair), "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t, "--role", "nobody"); err == nil || !strings.Contains(out, "nobody") {
		t.Fatal(err, out)
	}
	first, out := x.start(t)
	until(t, func() bool { return working(x.workers(t)) == 1 })
	ids := x.workers(t)
	if text, err := x.run(t); err == nil || !strings.Contains(text, "another run works") {
		t.Error("a second router started:", err, text)
	}
	if now := x.workers(t); !slices.Equal(ids, now) {
		t.Error("the second router touched the worker of the first:", ids, now)
	}
	first.Process.Signal(syscall.SIGTERM)
	if err := first.Wait(); err == nil {
		t.Error("a stopped run ended well:", out)
	}
	if left, _ := filepath.Glob(filepath.Join(x.dir, "data", "route-*", "tickets", "*.json")); len(left) != 0 {
		b, _ := os.ReadFile(left[0])
		t.Errorf("a result of a stopped or forbidden job was kept: %s", b)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go x.release(ctx, t)
	if text, err := x.run(t); err != nil {
		t.Error(err, text)
	}
	if _, p := f.seen(t, repo); len(p) != 1 {
		t.Error(len(p), "requests")
	}
}

// The orchestrator takes an agent without a sign of life for dead after five minutes. A job may work longer.
func TestLongJob(t *testing.T) {
	if testing.Short() {
		t.Skip("takes six minutes")
	}
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	x := newFactory(t, f, f.url, repo, "sleep 330; "+repair, "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	cmd, out := x.start(t)
	limit := time.AfterFunc(9*time.Minute, func() { cmd.Process.Kill() }) // otherwise it starts again without end
	defer limit.Stop()
	if err := cmd.Wait(); err != nil {
		t.Error(err, out)
	}
	if _, p := f.seen(t, repo); len(p) != 1 || x.rounds(t) != 1 {
		t.Errorf("%d requests, %d rounds\n%s", len(p), x.rounds(t), out)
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
