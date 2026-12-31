package e2e

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The real binary, sandbox and forge. A step fails twice, and the job still ends with one request.
// With recover: 0 it stops at the first failure and leaves nothing behind.
func TestRecover(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)
	real, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	// project sets the number of the project. It counts more than limits.repair_rounds, which newJob sets to 0.
	project := func(j *job, n, forge string) {
		file := filepath.Join(j.dir, "factory.yaml")
		b, _ := os.ReadFile(file)
		text := strings.Replace(string(b), "routes:\n  - from:", "routes:\n  - recover: "+n+"\n    from:", 1)
		if text == string(b) {
			t.Fatal("factory.yaml has another form now")
		}
		if forge != "" {
			text = strings.Replace(text, s.url, forge, 1)
		}
		os.WriteFile(file, []byte(text), 0o600)
	}
	count := func(j *job, what string) int {
		b, _ := os.ReadFile(filepath.Join(j.dir, "data", "audit.jsonl"))
		return bytes.Count(b, []byte(what))
	}
	for name, c := range map[string]struct {
		tries  string
		opened bool
	}{"three tries": {"3", true}, "switched off": {"0", false}} {
		check := func(t *testing.T, j *job, repo, step string) {
			out, err := j.run("run")
			_, pulls := s.seen(t, repo)
			if c.opened {
				if err != nil || len(pulls) != 1 || pulls[0].State != "open" {
					t.Errorf("want one open request, got %d: %v %s", len(pulls), err, out)
				}
				if n := count(j, `"action":"recover"`); n != 2 || count(j, `"step":"`+step+`"`) != 2 {
					t.Errorf("%d records of a try, want 2 at %s", n, step)
				}
			} else if err == nil || len(pulls) != 0 || count(j, `"action":"recover"`) != 0 {
				t.Errorf("want a stop at the first failure, got %d requests: %v %s", len(pulls), err, out)
			}
		}
		t.Run("sandbox does not start, "+name, func(t *testing.T) {
			t.Parallel()
			repo := "s" + random()[:8]
			s.newRepo(t, repo)
			j := newJob(t, bin, s, repo, ticket, fix, "")
			project(j, c.tries, "")
			// A docker that cannot create the first two containers of this job, beside those of gitleaks, which come first.
			shim := t.TempDir()
			script := "#!/bin/sh\ncase \"$*\" in *gitleaks*) exec " + real + " \"$@\";; esac\nif [ \"$1\" = create ] && [ ! -e " + shim + "/2 ]; then\n  [ -e " + shim + "/1 ] && : > " + shim + "/2\n  : > " + shim + "/1\n" +
				"  echo 'Error response from daemon: try later' >&2; exit 1\nfi\nexec " + real + " \"$@\"\n"
			if err := os.WriteFile(filepath.Join(shim, "docker"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			j.path = shim + string(os.PathListSeparator) + j.path
			check(t, j, repo, "build")
		})
		t.Run("forge breaks, "+name, func(t *testing.T) {
			t.Parallel()
			repo := "f" + random()[:8]
			s.newRepo(t, repo)
			to, _ := url.Parse(s.url)
			proxy, broken := httputil.NewSingleHostReverseProxy(to), atomic.Int32{}
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls") && broken.Add(1) <= 2 {
					http.Error(w, "broken", http.StatusInternalServerError)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			defer front.Close()
			j := newJob(t, bin, s, repo, ticket, fix, "")
			project(j, c.tries, front.URL)
			check(t, j, repo, "request")
		})
	}
}
