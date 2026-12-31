// Package govern proves features 11 and 12, autonomy and the panel with a real Gitea, real
// containers and the real binary, and judges by what they show.
package govern

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	giteaImage = "gitea/gitea:1.24-rootless"
	worker     = "alpine:3.25"
)

// TestMain builds the program once for all tests.
func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		fmt.Println("skipped: needs Docker")
		return
	}
	bin = filepath.Join(must(os.MkdirTemp("", "proofmill-govern-")), "proofmill")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/sortie").CombinedOutput(); err != nil {
		fmt.Printf("%v: %s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	if forge != nil {
		exec.Command("docker", "rm", "-f", "-v", forge.name).Run()
	}
	os.RemoveAll(filepath.Dir(bin))
	os.Exit(code)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var bin string

var dockerHost = func() string {
	out, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	return strings.TrimSpace(string(out))
}()

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func random() string {
	return hex.EncodeToString(fmt.Appendf(nil, "%08x", rand.Uint32())[:4]) + fmt.Sprintf("%08x", rand.Uint32())
}

// freePort stays below the ports that the system gives away by itself. One of those could be taken
// again before the container starts.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 20000 + rand.IntN(10000)
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// wait polls until ok. It is a guard against hanging, not a measurement.
func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened: " + what)
		}
	}
}

type server struct {
	name, url, token string
	bin              string // instead of the program that all tests share
}

var (
	forge     *server
	forgeOnce sync.Once
)

// gitea starts one throwaway Gitea for all tests of this package.
func gitea(t *testing.T) *server {
	t.Helper()
	forgeOnce.Do(func() {
		port := freePort(t)
		s := &server{name: "proofmill-govern-gitea-" + random(), url: fmt.Sprintf("http://127.0.0.1:%d", port)}
		forge = s
		docker(t, "run", "-d", "--pull", "missing", "--name", s.name, "--label", "proofmill.ws=govern",
			"-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
			"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3", "-e", "GITEA__database__SQLITE_TIMEOUT=30000",
			"-e", "GITEA__database__SQLITE_JOURNAL_MODE=WAL", // many tests write at once, and a lost write leaves a request without its branch
			"-e", "GITEA__server__ROOT_URL="+s.url+"/", "-e", "GITEA__server__OFFLINE_MODE=true",
			"-e", "GITEA__service__DISABLE_REGISTRATION=true", giteaImage)
		wait(t, "Gitea answers", func() bool {
			resp, err := http.Get(s.url + "/api/healthz")
			if err != nil {
				return false
			}
			resp.Body.Close()
			return resp.StatusCode == 200
		})
		docker(t, "exec", s.name, "gitea", "admin", "user", "create", "--username", "factory", "--password", random()+random(),
			"--email", "factory@example.com", "--admin", "--must-change-password=false")
		out := docker(t, "exec", s.name, "gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
		s.token = out[strings.LastIndexAny(out, "\n ")+1:]
	})
	if forge == nil || forge.token == "" {
		t.Fatal("Gitea did not start")
	}
	return forge
}

// api asks again when Gitea answers 500: its SQLite refuses a table at once, without the timeout
// above, while another test writes to it.
func (s *server) api(t *testing.T, method, path string, in, out any) int {
	t.Helper()
	for try := 1; ; try++ {
		code, text := s.once(t, method, path, in, out)
		if code != 500 || try == 20 {
			return code
		}
		t.Logf("Gitea answered 500 to %s %s: %s", method, path, text)
		time.Sleep(250 * time.Millisecond)
	}
}

func (s *server) once(t *testing.T, method, path string, in, out any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, s.url+"/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "token "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ = io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, string(b)
}

func (s *server) file(t *testing.T, repo, path, text, branch, newBranch string) {
	t.Helper()
	in := map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "add " + path, "branch": branch}
	if newBranch != "" {
		in["new_branch"] = newBranch
	}
	if c := s.api(t, "POST", "/repos/factory/"+repo+"/contents/"+path, in, nil); c != 201 {
		t.Fatal("create file:", c)
	}
}

func (s *server) emptyRepo(t *testing.T) string {
	t.Helper()
	name := "r" + random()
	if c := s.api(t, "POST", "/user/repos", map[string]any{"name": name, "auto_init": true, "default_branch": "main"}, nil); c != 201 {
		t.Fatal("create repo:", c)
	}
	return name
}

// newRepo holds a small shell program with a planted bug: it adds instead of multiplying.
func (s *server) newRepo(t *testing.T) string {
	t.Helper()
	name := s.emptyRepo(t)
	s.file(t, name, "times.sh", "#!/bin/sh\necho $(($1 + $2))\n", "main", "")
	s.file(t, name, "test.sh", "#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ]\n", "main", "")
	return name
}

type pull struct {
	Number    int
	State     string
	Merged    bool
	Mergeable bool
	Title     string
	Body      string
	Head      struct{ SHA string }
}

func (s *server) pulls(t *testing.T, repo string) (out []pull) {
	t.Helper()
	if c := s.api(t, "GET", "/repos/factory/"+repo+"/pulls?state=all", nil, &out); c != 200 {
		t.Fatal("pulls:", c)
	}
	return
}

const (
	fix    = `sed -i 's/+/*/' times.sh`
	ticket = `key: T-1
title: times.sh gives a wrong result
body: 3 times 4 should be 12
author: sample
labels: [factory]
plan:
  scope: Multiply instead of add
  files: [times.sh]
  risk_class: code
  acceptance_checks:
    - { name: unit test, command: sh test.sh }
  expected_result: sh test.sh passes
`
)

// newJob writes a factory.yaml and one ticket, and returns their folder.
func (s *server) newJob(t *testing.T, repo, sandbox, script, extra string) string {
	t.Helper()
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	os.WriteFile(filepath.Join(dir, "tickets", "t.yaml"), []byte(ticket), 0o600)
	cmd, _ := json.Marshal([]string{"sh", "-c", script})
	os.WriteFile(filepath.Join(dir, "factory.yaml"), fmt.Appendf(nil, `version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: %q, token: "env:PROOFMILL_E2E_GITEA" }
routes:
  - from: { connection: tickets, labels: [factory] }
    to: { connection: forge, repos: [factory/%s] }
features:
  sandbox: { on: true, provider: %s, image: %q, command: %s }
%s`, s.url, repo, sandbox, worker, cmd, extra), 0o600)
	return dir
}

func (s *server) command(t *testing.T, dir string, args ...string) *exec.Cmd {
	c := exec.CommandContext(t.Context(), cmp.Or(s.bin, bin), args...)
	c.Dir = dir
	// No variable, login or home folder of this machine reaches the program under test.
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DOCKER_HOST=" + dockerHost, "PROOFMILL_E2E_GITEA=" + s.token}
	return c
}

func (s *server) run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	out, err := s.command(t, dir, args...).CombinedOutput()
	return string(out), err
}
