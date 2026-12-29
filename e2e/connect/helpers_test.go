// Package connect runs whole jobs between trackers and forges and judges by what these show.
// Gitea and GitLab are real servers in containers. GitHub, Jira and Linear are stubs.
package connect

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	mathrand "math/rand/v2"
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
	fix        = `sed -i 's/+/*/' times.sh`
)

type m = map[string]any

var code = map[string]string{
	"times.sh": "#!/bin/sh\necho $(($1 + $2))\n",
	"test.sh":  "#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ] && echo '3 times 4 is 12'\n",
}

// body is a ticket text with a plan in it.
const body = "3 times 4 should be 12. Thanks @everyone\n\n```yaml\n" + planOnly + "```\nBye.\n"

const planOnly = `proofmill-plan:
  scope: Multiply instead of add
  files: [times.sh]
  risk_class: code
  acceptance_checks:
    - { name: unit test, command: sh test.sh }
  expected_result: sh test.sh passes
`

func short(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	t.Parallel() // the package has to end within Go's limit of 10 minutes
}

func random() string { b := make([]byte, 6); rand.Read(b); return hex.EncodeToString(b) }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// container starts a labelled container and removes it when the test ends.
func container(t *testing.T, kind string, args ...string) string {
	t.Helper()
	name := "proofmill-connect-" + kind + "-" + random()
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	docker(t, append([]string{"run", "-d", "--pull", "missing", "--name", name, "--label", "proofmill.ws=connect"}, args...)...)
	return name
}

// freePort stays below the ports that the system gives away by itself. One of those could be taken
// again before the container starts.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 20000 + mathrand.IntN(10000)
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// server is a forge with an API that takes and gives JSON.
type server struct {
	url, api, auth, token string
	client                *http.Client
}

func (s *server) call(t *testing.T, method, path string, in, out any) int {
	t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, s.api+path, bytes.NewReader(b))
	req.Header.Set("Authorization", s.auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		t.Logf("%s %s: %d %.300s", method, path, resp.StatusCode, b)
	} else if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func (s *server) must(t *testing.T, method, path string, in, out any) {
	t.Helper()
	if c := s.call(t, method, path, in, out); c/100 != 2 {
		t.Fatalf("%s %s: %d", method, path, c)
	}
}

func startGitea(t *testing.T) *server {
	t.Helper()
	port := freePort(t)
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	name := container(t, "gitea", "-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
		"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3",
		"-e", "GITEA__server__ROOT_URL="+url+"/", "-e", "GITEA__server__OFFLINE_MODE=true",
		"-e", "GITEA__service__DISABLE_REGISTRATION=true", giteaImage)
	wait(t, name, 2*time.Minute, func() bool {
		resp, err := http.Get(url + "/api/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	s := &server{url: url, api: url + "/api/v1", client: http.DefaultClient}
	s.token = giteaUser(t, name, "factory", "--admin")
	s.auth = "token " + s.token
	return s
}

func giteaUser(t *testing.T, container, user string, more ...string) string {
	t.Helper()
	docker(t, append([]string{"exec", container, "gitea", "admin", "user", "create", "--username", user, "--password", random() + "Aa1",
		"--email", user + "@example.com", "--must-change-password=false"}, more...)...)
	out := docker(t, "exec", container, "gitea", "admin", "user", "generate-access-token", "--username", user, "--scopes", "all", "--raw")
	return out[strings.LastIndexAny(out, "\n ")+1:]
}

func wait(t *testing.T, name string, limit time.Duration, ready func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !ready(); time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("%s did not start: %s", name, docker(t, "logs", "--tail", "20", name))
		}
	}
}

func giteaRepo(t *testing.T, s *server, name string) string {
	t.Helper()
	s.must(t, "POST", "/user/repos", m{"name": name, "auto_init": true, "default_branch": "main"}, nil)
	for path, text := range code {
		s.must(t, "POST", "/repos/factory/"+name+"/contents/"+path,
			m{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "add", "branch": "main"}, nil)
	}
	return "factory/" + name
}

type giteaPull struct {
	Number int
	State  string
	Merged bool
	Body   string
	URL    string `json:"html_url"`
	Head   struct{ Ref, SHA string }
}

func giteaPulls(t *testing.T, s *server, repo string) (out []giteaPull) {
	t.Helper()
	s.must(t, "GET", "/repos/"+repo+"/pulls?state=all", nil, &out)
	return
}

func giteaBranches(t *testing.T, s *server, repo string) (out []string) {
	t.Helper()
	var bs []struct{ Name string }
	s.must(t, "GET", "/repos/"+repo+"/branches", nil, &bs)
	for _, b := range bs {
		out = append(out, b.Name)
	}
	return
}

var (
	once   sync.Once
	binary string
	dir    string
	failed string
)

func TestMain(t *testing.M) {
	c := t.Run()
	if dir != "" {
		os.RemoveAll(dir)
	}
	os.Exit(c)
}

func build(t *testing.T) string {
	t.Helper()
	once.Do(func() {
		dir, _ = os.MkdirTemp("", "proofmill-connect-")
		binary = filepath.Join(dir, "proofmill")
		if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/sortie").CombinedOutput(); err != nil {
			failed = string(out)
		}
	})
	if failed != "" {
		t.Fatal(failed)
	}
	return binary
}

// factory is one installation: a config, a data folder and the tokens as variables.
type factory struct {
	bin, dir string
	env      []string
	config   m
}

// newFactory routes tickets of connection "in" to repos of connection "out".
func newFactory(t *testing.T, in, out m, inToken, outToken string, from m, repos []string, script string) *factory {
	t.Helper()
	f := &factory{bin: build(t), dir: t.TempDir(), env: []string{"PROOFMILL_IN=" + inToken, "PROOFMILL_OUT=" + outToken}}
	from["connection"] = "in"
	if in["type"] != "file" {
		in["token"] = "env:PROOFMILL_IN"
	}
	out["token"] = "env:PROOFMILL_OUT"
	f.config = m{"version": 1, "connections": m{"in": in, "out": out},
		"routes":   []any{m{"from": from, "to": m{"connection": "out", "repos": repos}}},
		"features": m{"sandbox": m{"on": true, "provider": "docker", "image": worker, "command": []string{"sh", "-c", script}}},
		"limits":   m{"repair_rounds": 0}}
	return f
}

func (f *factory) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	b, _ := json.Marshal(f.config) // JSON is YAML
	os.WriteFile(filepath.Join(f.dir, "factory.yaml"), b, 0o600)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Dir = f.dir
	host, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	// No variable, login or home folder of this machine reaches the program under test.
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.dir, "DOCKER_HOST=" + strings.TrimSpace(string(host))}, f.env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// forget removes the database, as after a lost disk. The forge must still prevent a second job.
func (f *factory) forget(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(f.dir, "data")); err != nil {
		t.Fatal(err)
	}
}

// holds says which files below the folder contain a text.
func (f *factory) holds(text string) (out []string) {
	filepath.WalkDir(f.dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(text)) {
				out = append(out, p)
			}
		}
		return nil
	})
	return
}
