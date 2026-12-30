package run

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/router"
)

// Whole jobs with the faults of the table that matter most: no work is lost, no ticket gets a second request,
// and the audit log stays whole. How a job has to end comes from the table.

// drop ends the connection in the middle, as a network does that goes away.
func drop(w http.ResponseWriter) {
	if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
		c.Close()
	}
}

// full is a run on a full disk: no file can grow beyond this size. bash counts in 1024 bytes everywhere, and sh does not.
func (x *factory) full(t *testing.T, kb int64) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", fmt.Sprintf(`ulimit -f %d && exec "$0" run`, kb), must(t, binary))
	cmd.Dir = x.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + x.dir, "TMPDIR=" + filepath.Join(x.dir, "tmp"), "DOCKER_HOST=" + dockerHost(), "PROOFMILL_E2E_GITEA=" + x.f.token}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// roomFor is a run in which the audit log can grow by this many KB. The log is the longest file, so it is
// the first one without room, in the middle of the job.
func roomFor(kb int64) func(*testing.T, *factory) (string, error) {
	return func(t *testing.T, x *factory) (string, error) {
		t.Helper()
		file := audit.File(filepath.Join(x.dir, "data"))
		os.Mkdir(filepath.Dir(file), 0o700)
		log, err := audit.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		size := func() int64 {
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			return info.Size()
		}
		note := func(n int64) {
			if _, err := log.Append("test", "note", "", strings.Repeat("x", int(n))); err != nil {
				t.Fatal(err)
			}
		}
		for range 800 { // more than the database and what git writes
			note(5000)
		}
		before := size()
		note(0)
		note(2048 - (2*size()-before)%1024) // now it ends at a full KB
		from := size()
		out, err := x.full(t, from/1024+kb)
		if !strings.Contains(out, "audit.jsonl: file too large") {
			t.Errorf("setup: the log did not become full: %s", out)
		}
		return out, err
	}
}

func TestFaults(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	const once = "limits: { repair_rounds: 0 }\n" // the first error ends the run
	list := func(r *http.Request) bool { return r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls") }
	for name, c := range map[string]struct {
		breaks  func(n int32, w http.ResponseWriter, r *http.Request, pass http.Handler) bool // the call number n that is meant
		meant   func(r *http.Request) bool
		command string
		more    string
		run     func(t *testing.T, x *factory) (string, error) // the run with the fault, when it is no plain one
		rounds  int
	}{
		"forge-down": {meant: opening, breaks: func(_ int32, w http.ResponseWriter, _ *http.Request, _ http.Handler) bool {
			drop(w)
			return true
		}, more: once, rounds: 1},
		"forge-429": {meant: list, breaks: func(n int32, w http.ResponseWriter, _ *http.Request, _ http.Handler) bool {
			if n > 2 {
				return false
			}
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return true
		}, more: once, rounds: 1},
		"forge-half": {meant: list, breaks: func(n int32, w http.ResponseWriter, _ *http.Request, _ http.Handler) bool {
			if n > 1 {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`[{"number":`))
			return true
		}, rounds: 1},
		"push-cut": {meant: pushing, breaks: func(_ int32, w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
			r.Body.Read(make([]byte, 100))
			drop(w)
			return true
		}, more: once, rounds: 1},
		"answer-lost": {meant: opening, breaks: func(n int32, w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
			if n > 1 {
				return false
			}
			pass.ServeHTTP(httptest.NewRecorder(), r)
			drop(w)
			return true
		}, rounds: 1},
		"sandbox-killed": {command: "touch /tmp/running; [ -e /tmp/go ] || sleep 5; " + repair, run: func(t *testing.T, x *factory) (string, error) {
			cmd, out := x.start(t)
			until(t, func() bool { return working(x.workers(t)) == 1 })
			docker(t, "kill", x.workers(t)[0])
			err := cmd.Wait()
			return out.String(), err
		}, rounds: 1},
		"killed-at-the-writer": {command: "touch /tmp/running; sleep 5; " + repair, run: func(t *testing.T, x *factory) (string, error) {
			cmd, out := x.start(t)
			until(t, func() bool { return working(x.workers(t)) == 1 })
			cmd.Process.Kill()
			err := cmd.Wait()
			return out.String(), err
		}, rounds: 1},
		"disk-full at the plan":   {run: roomFor(1), rounds: 1},
		"disk-full at the writer": {run: roomFor(2), rounds: 1},
		"disk-full at the end":    {run: roomFor(3), rounds: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row, _, _ := strings.Cut(name, " ")
			i := slices.IndexFunc(router.Faults, func(f router.Fault) bool { return f.Name == row })
			if i < 0 {
				t.Fatal("the table does not have this case")
			}
			want := router.Faults[i]
			var well atomic.Bool
			var calls atomic.Int32
			front := between(t, f, func(w http.ResponseWriter, r *http.Request, pass http.Handler) bool {
				return c.breaks != nil && !well.Load() && c.meant(r) && c.breaks(calls.Add(1), w, r, pass)
			})
			repo := f.repo(t, 1)
			command := c.command
			if command == "" {
				command = repair
			}
			x := newFactory(t, f, front, repo, command, "", c.more)
			x.ticket(t, 1, ticket(1, "wrong result"))
			run := c.run
			if run == nil {
				run = func(t *testing.T, x *factory) (string, error) { return x.run(t) }
			}
			out, err := run(t, x)
			if (err == nil) != (want.Run == "opened") {
				t.Errorf("the run with the fault has to end as %s: %v %s", want.Run, err, out)
			}
			if c.breaks != nil && calls.Load() == 0 {
				t.Error("setup: nothing was broken")
			}
			well.Store(true)
			out, err = x.run(t)
			if err != nil {
				t.Errorf("the next run has to end as %s: %v %s", want.Next, err, out)
			}
			if b, p := f.seen(t, repo); len(p) != 1 || len(b) != 1 {
				t.Errorf("%d requests and the branches %v: %s", len(p), b, out)
			}
			if n := x.rounds(t); n != c.rounds {
				t.Errorf("the work was judged %d times, want %d", n, c.rounds)
			}
			if _, _, err := audit.Verify(filepath.Join(x.dir, "data", "audit.jsonl"), 0, ""); err != nil {
				t.Error("the audit log:", err)
			}
		})
	}
}

// Two factories start on one data folder in the same moment, again and again. One of them may come too late and
// find the work done; never do both work on it.
func TestFaultTwoFactories(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	x := newFactory(t, f, f.url, repo, repair, "", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	for range 3 {
		one, a := x.start(t)
		two, b := x.start(t)
		for _, r := range []struct {
			err error
			out string
		}{{one.Wait(), a.String()}, {two.Wait(), b.String()}} {
			if r.err != nil && !strings.Contains(r.out, "another run works") {
				t.Errorf("%v %s", r.err, r.out)
			}
		}
	}
	if _, p := f.seen(t, repo); len(p) != 1 || x.rounds(t) != 1 {
		t.Errorf("%d requests, the work was judged %d times", len(p), x.rounds(t))
	}
	if _, _, err := audit.Verify(filepath.Join(x.dir, "data", "audit.jsonl"), 0, ""); err != nil {
		t.Error("the audit log:", err)
	}
}
