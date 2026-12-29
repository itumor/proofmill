// Package e2e runs whole jobs against a real Gitea container and judges by what Gitea shows.
package e2e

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
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/sandbox"
)

const (
	gitea  = "gitea/gitea:1.24-rootless"
	worker = "alpine:3.25"
)

var limits = contract.Limits{CPU: 1, MemoryMB: 256, TimeoutS: 60}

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

func random() string { b := make([]byte, 12); rand.Read(b); return hex.EncodeToString(b) }

// start runs a throwaway Gitea that listens on this machine only.
func start(t *testing.T) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	s := &server{name: "proofmill-gitea-" + random()[:8], url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	label := "proofmill.test=1"
	if os.Getenv("PROOFMILL_KEEP") != "" {
		label = "proofmill.demo=1" // what make demo-clean removes
	}
	docker(t, "run", "-d", "--pull", "missing", "--name", s.name, "--label", label,
		"-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
		"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3",
		"-e", "GITEA__server__ROOT_URL="+s.url+"/", "-e", "GITEA__server__OFFLINE_MODE=true",
		"-e", "GITEA__service__DISABLE_REGISTRATION=true", gitea)
	if os.Getenv("PROOFMILL_KEEP") == "" {
		t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", s.name).Run() })
	}
	for i := 0; ; i++ {
		if resp, err := http.Get(s.url + "/api/healthz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if i > 120 {
			t.Fatal("Gitea did not start: " + docker(t, "logs", "--tail", "20", s.name))
		}
		time.Sleep(500 * time.Millisecond)
	}
	docker(t, "exec", s.name, "gitea", "admin", "user", "create", "--username", "factory", "--password", random(),
		"--email", "factory@example.com", "--admin", "--must-change-password=false")
	out := docker(t, "exec", s.name, "gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
	s.token = out[strings.LastIndexAny(out, "\n ")+1:]
	return s
}

func (s *server) api(t *testing.T, method, path string, in, out any) int {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.url+"/api/v1"+path, body)
	req.Header.Set("Authorization", "token "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

// newRepo holds a small shell program with a planted bug: it adds instead of multiplying.
func (s *server) newRepo(t *testing.T, name string) {
	t.Helper()
	if c := s.api(t, "POST", "/user/repos", map[string]any{"name": name, "auto_init": true, "default_branch": "main"}, nil); c != 201 {
		t.Fatal("create repo:", c)
	}
	for path, text := range map[string]string{
		"times.sh": "#!/bin/sh\necho $(($1 + $2))\n",
		"test.sh":  "#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ] && echo '3 times 4 is 12'\n",
	} {
		if c := s.api(t, "POST", "/repos/factory/"+name+"/contents/"+path, map[string]string{
			"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "add " + path, "branch": "main"}, nil); c != 201 {
			t.Fatal("create file:", c)
		}
	}
}

type pull struct {
	Number int
	State  string
	Merged bool
	Body   string
	URL    string `json:"html_url"`
	Head   struct{ Ref, SHA string }
}

// seen returns every branch and request on the forge.
func (s *server) seen(t *testing.T, repo string) (branches []string, pulls []pull) {
	t.Helper()
	var bs []struct{ Name string }
	if c := s.api(t, "GET", "/repos/factory/"+repo+"/branches", nil, &bs); c != 200 {
		t.Fatal("branches:", c)
	}
	for _, b := range bs {
		branches = append(branches, b.Name)
	}
	if c := s.api(t, "GET", "/repos/factory/"+repo+"/pulls?state=all", nil, &pulls); c != 200 {
		t.Fatal("pulls:", c)
	}
	return
}

const ticket = `key: T-1
title: times.sh gives a wrong result
body: 3 times 4 should be 12. Thanks @everyone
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
	path     string // where the program finds docker and git
}

func newJob(t *testing.T, bin string, s *server, repo, ticketText, workerScript, extra string) *job {
	t.Helper()
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	os.WriteFile(filepath.Join(dir, "tickets", "t.yaml"), []byte(ticketText), 0o600)
	cmd, _ := json.Marshal([]string{"sh", "-c", workerScript})
	if !strings.Contains(extra, "limits:") {
		extra += "limits: { repair_rounds: 0 }\n"
	}
	os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(fmt.Sprintf(`version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: %q, token: env:PROOFMILL_E2E_GITEA }
routes:
  - from: { connection: tickets, labels: [factory] }
    to: { connection: forge, repos: [factory/%s] }
features:
  sandbox: { on: true, provider: docker, image: %q, command: %s }
%s`, s.url, repo, worker, cmd, extra)), 0o600)
	return &job{bin, dir, s, os.Getenv("PATH")}
}

func (j *job) run(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := j.command(ctx, args...).CombinedOutput()
	return string(out), err
}

func (j *job) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, j.bin, args...)
	cmd.Dir = j.dir
	// No variable, login or home folder of this machine reaches the program under test.
	cmd.Env = []string{"PATH=" + j.path, "HOME=" + j.dir, "DOCKER_HOST=" + dockerHost, "PROOFMILL_E2E_GITEA=" + j.s.token}
	return cmd
}

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "proofmill")
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/sortie").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return bin
}

func TestSkeleton(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)

	t.Run("ticket becomes one request with evidence", func(t *testing.T) {
		s.newRepo(t, "good")
		j := newJob(t, bin, s, "good", ticket, fix, "")
		if out, err := j.run("doctor"); err != nil {
			t.Fatal(err, out)
		}
		for i := 0; i < 3; i++ {
			if out, err := j.run("run"); err != nil {
				t.Fatal(err, out)
			}
		}
		branches, pulls := s.seen(t, "good")
		if len(pulls) != 1 || len(branches) != 2 {
			t.Fatalf("want 1 request and 2 branches, got %d and %v", len(pulls), branches)
		}
		p := pulls[0]
		if p.State != "open" || p.Merged || p.Head.Ref != "proofmill/T-1" {
			t.Errorf("%+v", p)
		}
		for _, want := range []string{"3 times 4 is 12", "Patch SHA-256", "unit test: passed", "Audit record"} {
			if !strings.Contains(p.Body, want) {
				t.Errorf("the request does not show %q", want)
			}
		}
		if strings.Contains(p.Body, s.token) {
			t.Error("the request shows the token")
		}
		var f struct{ Content string }
		s.api(t, "GET", "/repos/factory/good/contents/times.sh?ref=proofmill/T-1", nil, &f)
		if b, _ := base64.StdEncoding.DecodeString(f.Content); !strings.Contains(string(b), "$1 * $2") {
			t.Errorf("the branch holds %q", b)
		}
		out, err := j.run("audit", "checkpoint")
		if err != nil {
			t.Fatal(err, out)
		}
		verify := append(strings.Fields(out), "audit", "verify")
		if out, err := j.run(verify...); err != nil {
			t.Error(err, out)
		}
		log := filepath.Join(j.dir, "data", "audit.jsonl")
		b, _ := os.ReadFile(log)
		if bytes.Contains(b, []byte(s.token)) {
			t.Error("the audit log holds the token")
		}
		os.WriteFile(log, bytes.Replace(b, []byte("T-1"), []byte("T-2"), 1), 0o600)
		if out, err := j.run(verify...); err == nil {
			t.Error("a changed log was accepted:", out)
		}
		t.Log("request:", p.URL)
	})

	// Each case must leave nothing on the forge. They use separate repos, so they run side by side.
	t.Run("refused", func(t *testing.T) {
		for name, c := range map[string]struct{ ticket, worker, extra, want string }{
			"fake secret":        {ticket, fix + `; echo "# AK""IAFAKEFAKEFAKEFAKE" >> times.sh`, "", "AWS key"},
			"file outside plan":  {ticket, fix + `; echo 'true' > test.sh`, "", "outside the plan"},
			"plan without check": {strings.Replace(ticket, "    - { name: unit test, command: sh test.sh }", "    []", 1), fix, "", "acceptance_checks"},
			"check fails":        {ticket, `sed -i 's/+/-/' times.sh`, "", "failed with exit code 1"},
			"hidden CI change":   {strings.Replace(ticket, "[times.sh]", "[times.sh, .gitea/workflows/x.yml]", 1), fix + `; mkdir -p .gitea/workflows; echo a > .gitea/workflows/x.yml`, "", "class ci_config"},
			"secret in ticket":   {strings.Replace(ticket, "wrong result", "wrong AK"+"IAFAKEFAKEFAKEFAKE", 1), fix, "", "ticket or plan contains"},
			"request off":        {ticket, fix, "  request: { on: false }\n", "nothing was pushed"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				repo := "r" + random()[:8]
				s.newRepo(t, repo)
				out, _ := newJob(t, bin, s, repo, c.ticket, c.worker, c.extra).run("run")
				if !strings.Contains(out, c.want) {
					t.Errorf("want %q in %s", c.want, out)
				}
				if branches, pulls := s.seen(t, repo); len(branches) != 1 || len(pulls) != 0 {
					t.Errorf("the forge shows %v and %d requests", branches, len(pulls))
				}
			})
		}
	})

	t.Run("a failed check goes back to the worker", func(t *testing.T) {
		s.newRepo(t, "repair")
		script := `if grep -q 'exit code 1' ../job/feedback.txt; then sed -i 's/-/*/' times.sh; else sed -i 's/+/-/' times.sh; fi`
		if out, err := newJob(t, bin, s, "repair", ticket, script, "limits: { repair_rounds: 2 }\n").run("run"); err != nil {
			t.Fatal(err, out)
		}
		if _, pulls := s.seen(t, "repair"); len(pulls) != 1 || !strings.Contains(pulls[0].Body, "Repairs:  1") {
			t.Errorf("%+v", pulls)
		}
	})

	t.Run("an impossible job stops at the limit", func(t *testing.T) {
		s.newRepo(t, "impossible")
		j := newJob(t, bin, s, "impossible", ticket, `echo "# try" >> times.sh`, "limits: { repair_rounds: 2 }\n")
		if out, err := j.run("run"); err == nil {
			t.Error(out)
		}
		if b, _ := os.ReadFile(filepath.Join(j.dir, "data", "audit.jsonl")); bytes.Count(b, []byte(`"action":"round"`)) != 3 {
			t.Errorf("want one try and two repairs: %s", b)
		}
		if branches, pulls := s.seen(t, "impossible"); len(branches) != 1 || len(pulls) != 0 {
			t.Errorf("the forge shows %v and %d requests", branches, len(pulls))
		}
	})

	t.Run("sandbox is closed", func(t *testing.T) {
		t.Setenv("PROOFMILL_FAKE_SECRET", "must-stay-outside")
		ip := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.name)
		probe := `wget -q -T 3 -O /dev/null http://` + ip + `:3000/api/healthz && echo LEAK network
env | grep -q must-stay-outside && echo LEAK variable
[ "$(id -u)" = 0 ] && echo LEAK root
[ -S /var/run/docker.sock ] && echo LEAK socket
touch /etc/x 2>/dev/null && echo LEAK root filesystem
echo done`
		src := t.TempDir()
		o, err := sandbox.Docker{}.Run(context.Background(), ports.Run{Image: worker, Source: src, Command: []string{"sh", "-c", probe}, Limits: limits})
		if err != nil || strings.Contains(o.Log, "LEAK") || !strings.Contains(o.Log, "done") {
			t.Error(err, o.Log)
		}
		// Control: the same probe in an ordinary container finds the leaks, so it can see them.
		open := docker(t, "run", "--rm", "--pull", "never", "-e", "X=must-stay-outside", worker, "sh", "-c", probe)
		for _, want := range []string{"LEAK network", "LEAK variable", "LEAK root\n", "LEAK root filesystem"} {
			if !strings.Contains(open, want) {
				t.Errorf("the probe cannot see: %s", want)
			}
		}
	})

	t.Run("a stuck worker is stopped", func(t *testing.T) {
		l := limits
		l.TimeoutS = 3
		// The odd number tells this container from those of other test runs on the same machine.
		mark := fmt.Sprintf("60%d", os.Getpid())
		running := func() bool {
			return strings.Contains(docker(t, "ps", "-a", "--no-trunc", "--filter", "label=proofmill.sandbox=1", "--format", "{{.Command}}"), "sleep "+mark)
		}
		done := make(chan error, 1)
		src := t.TempDir()
		go func() {
			_, err := sandbox.Docker{}.Run(context.Background(), ports.Run{Image: worker, Source: src, Command: []string{"sleep", mark}, Limits: l})
			done <- err
		}()
		// Control: the container is visible while it runs, so its absence later means something.
		seen := false
		var err error
		for ended := false; !ended; {
			select {
			case err = <-done:
				ended = true
			case <-time.After(100 * time.Millisecond):
				seen = seen || running()
			}
		}
		if !seen {
			t.Error("the check never saw the running container")
		}
		if err == nil || !strings.Contains(err.Error(), "stopped after") {
			t.Error(err)
		}
		if running() {
			t.Error("the container is still there")
		}
	})
}
