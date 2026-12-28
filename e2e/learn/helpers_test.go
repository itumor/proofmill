// Package learn proves features 9, 10 and 17, the external engine, the overlay and undo against a
// real Gitea container. It judges by what the forge shows, not by the factory's log.
package learn

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/waittest"
)

const (
	gitea  = "gitea/gitea:1.24-rootless"
	worker = "alpine:3.25"
)

var dockerHost = func() string {
	out, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	return strings.TrimSpace(string(out))
}()

type server struct{ name, url, token string }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func random() string { b := make([]byte, 8); rand.Read(b); return hex.EncodeToString(b) }

var (
	forgeOnce sync.Once
	shared    *server
	binary    string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if shared != nil {
		exec.Command("docker", "rm", "-f", "-v", shared.name).Run()
	}
	os.RemoveAll(filepath.Dir(binary))
	os.Exit(code)
}

// start gives all tests one Gitea that listens on this machine only, and one binary.
func start(t *testing.T) (*server, string) {
	t.Helper()
	forgeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "proofmill-learn-")
		if err != nil {
			t.Fatal(err)
		}
		binary = filepath.Join(dir, "proofmill")
		if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/sortie").CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()
		s := &server{name: "proofmill-learn-gitea-" + random()[:8], url: fmt.Sprintf("http://127.0.0.1:%d", port)}
		docker(t, "run", "-d", "--pull", "missing", "--name", s.name, "--label", "proofmill.ws=learn", "--memory", "1g",
			"--tmpfs", "/var/lib/gitea:exec,uid=1000,gid=1000,mode=0750", // a busy disk makes its database take a minute
			"-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
			"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3",
			"-e", "GITEA__server__ROOT_URL="+s.url+"/", "-e", "GITEA__server__OFFLINE_MODE=true",
			"-e", "GITEA__service__DISABLE_REGISTRATION=true", gitea)
		shared = s
		for began := time.Now(); ; {
			if resp, err := http.Get(s.url + "/api/healthz"); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					break
				}
			}
			if time.Since(began) > waittest.HangGuard {
				t.Fatal("Gitea did not start: " + docker(t, "logs", "--tail", "20", s.name))
			}
			time.Sleep(500 * time.Millisecond)
		}
		docker(t, "exec", s.name, "gitea", "admin", "user", "create", "--username", "factory", "--password", random(),
			"--email", "factory@example.com", "--admin", "--must-change-password=false")
		out := docker(t, "exec", s.name, "gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
		s.token = out[strings.LastIndexAny(out, "\n ")+1:]
	})
	if shared == nil || shared.token == "" {
		t.Fatal("no Gitea")
	}
	return shared, binary
}

func (s *server) api(t *testing.T, method, path string, in, out any) int {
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
	body, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

var app = map[string]string{
	"times.sh": "#!/bin/sh\necho $(($1 + $2))\n",
	"test.sh":  "#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ] && echo '3 times 4 is 12'\n",
}

// repo makes a repo with files and returns its full name.
func (s *server) repo(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	name += "-" + random()[:6]
	if c := s.api(t, "POST", "/user/repos", map[string]any{"name": name, "auto_init": true, "default_branch": "main",
		"default_delete_branch_after_merge": false}, nil); c != 201 {
		t.Fatal("create repo:", c)
	}
	for path, text := range files {
		s.commit(t, "factory/"+name, path, text)
	}
	return "factory/" + name
}

// commit writes a file to main, like a person with push rights.
func (s *server) commit(t *testing.T, repo, path, text string) {
	t.Helper()
	in := map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "write " + path, "branch": "main"}
	var old struct{ SHA string }
	method, want := "POST", 201
	if s.api(t, "GET", "/repos/"+repo+"/contents/"+path+"?ref=main", nil, &old) == 200 {
		in["sha"], method, want = old.SHA, "PUT", 200
	}
	if c := s.api(t, method, "/repos/"+repo+"/contents/"+path, in, nil); c != want {
		t.Fatal("write file:", c)
	}
}

// file returns the text of a file on a branch, or "" when there is none.
func (s *server) file(t *testing.T, repo, path, ref string) string {
	t.Helper()
	var f struct{ Content string }
	s.api(t, "GET", "/repos/"+repo+"/contents/"+path+"?ref="+ref, nil, &f)
	b, _ := base64.StdEncoding.DecodeString(f.Content)
	return string(b)
}

type pull struct {
	Number  int
	State   string
	Merged  bool
	Draft   bool
	Title   string
	Body    string
	URL     string `json:"html_url"`
	Head    struct{ Ref, SHA string }
	MergeID string `json:"merge_commit_sha"`
}

// pulls returns all requests, oldest first.
func (s *server) pulls(t *testing.T, repo string) []pull {
	t.Helper()
	var p []pull
	if c := s.api(t, "GET", "/repos/"+repo+"/pulls?state=all&sort=oldest", nil, &p); c != 200 {
		t.Fatal("pulls:", c)
	}
	return p
}

func (s *server) branches(t *testing.T, repo string) map[string]string {
	t.Helper()
	var b []struct {
		Name   string
		Commit struct{ ID string }
	}
	if c := s.api(t, "GET", "/repos/"+repo+"/branches", nil, &b); c != 200 {
		t.Fatal("branches:", c)
	}
	out := map[string]string{}
	for _, x := range b {
		out[x.Name] = x.Commit.ID
	}
	return out
}

// merge is the person who merges. Drafts lose their mark first, as in the web page.
func (s *server) merge(t *testing.T, repo string, p pull, style string) string {
	t.Helper()
	if p.Draft {
		if c := s.api(t, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, p.Number), map[string]string{"title": strings.TrimPrefix(p.Title, "WIP: ")}, nil); c != 201 {
			t.Fatal("ready:", c)
		}
	}
	code := 0
	for range 40 { // Gitea answers 405 while it still compares the branches
		if code = s.api(t, "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, p.Number), map[string]string{"Do": style}, nil); code == 200 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if code != 200 {
		t.Fatalf("merge %s: %d", style, code)
	}
	var now pull
	if c := s.api(t, "GET", fmt.Sprintf("/repos/%s/pulls/%d", repo, p.Number), nil, &now); c != 200 || !now.Merged || now.MergeID == "" {
		t.Fatalf("merge %s: the forge says %d %+v", style, c, now)
	}
	return now.MergeID
}

const ticket = `key: T-1
title: times.sh gives a wrong result
body: 3 times 4 should be 12.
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

const fix = `sed -i 's/+/*/' times.sh`

type job struct {
	bin, dir string
	s        *server
	env      []string
}

// newJob writes a config and one ticket. more is added below `features:`.
func newJob(t *testing.T, repos []string, ticketText, workerScript, engine, more string) *job {
	t.Helper()
	s, bin := start(t)
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	write(t, filepath.Join(dir, "tickets", "t.yaml"), ticketText)
	cmd, _ := json.Marshal([]string{"sh", "-c", workerScript})
	list, _ := json.Marshal(repos)
	if engine == "" {
		engine = "builtin"
	}
	if !strings.Contains(more, "limits:") {
		more += "limits: { repair_rounds: 0 }\n"
	}
	if !strings.Contains(more, "review_agent:") {
		more = "  review_agent: { on: false }\n" + more
	}
	if !strings.Contains(more, "deeper_checks:") {
		more = "  deeper_checks: { on: false }\n" + more
	}
	write(t, filepath.Join(dir, "factory.yaml"), fmt.Sprintf(`version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: %q, token: "env:PROOFMILL_E2E_GITEA" }
routes:
  - from: { connection: tickets, labels: [factory] }
    to: { connection: forge, repos: %s, order: %s }
    engine: %q
features:
  sandbox: { on: true, provider: docker, image: %q, command: %s }
%s`, s.url, list, list, engine, worker, cmd, more))
	return &job{bin: bin, dir: dir, s: s}
}

func write(t *testing.T, file, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(file), 0o700)
	mode := os.FileMode(0o600)
	if strings.HasPrefix(text, "#!") {
		mode = 0o700
	}
	if err := os.WriteFile(file, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func (j *job) cmd(args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	c := exec.CommandContext(ctx, j.bin, args...)
	c.Dir = j.dir
	// No variable, login or home folder of this machine reaches the program under test.
	c.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + j.dir, "DOCKER_HOST=" + dockerHost, "PROOFMILL_E2E_GITEA=" + j.s.token}, j.env...)
	return c, cancel
}

func (j *job) run(args ...string) (string, error) {
	c, cancel := j.cmd(args...)
	defer cancel()
	out, err := c.CombinedOutput()
	return string(out), err
}

func (j *job) must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := j.run(args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// refused runs a command that must end with an error that names want.
func (j *job) refused(t *testing.T, want string, args ...string) {
	t.Helper()
	out, err := j.run(args...)
	if err == nil || !strings.Contains(out, want) {
		t.Errorf("%v: want an error with %q, got %v\n%s", args, want, err, out)
	}
}
