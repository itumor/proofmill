package run

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

const giteaImage = "gitea/gitea:1.24-rootless"

// forge is one throwaway Gitea for all tests. Each test uses its own repo.
type forge struct{ name, url, token string }

var (
	gitea     *forge
	giteaOnce sync.Once
)

func startForge(t testing.TB) *forge {
	t.Helper()
	giteaOnce.Do(func() {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()
		f := &forge{name: "proofmill-run-gitea-" + random(), url: fmt.Sprintf("http://127.0.0.1:%d", port)}
		atExit(func() { exec.Command("docker", "rm", "-f", "-v", f.name).Run() })
		docker(t, "run", "-d", "--name", f.name, "--label", label, "-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
			"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3", "-e", "GITEA__server__ROOT_URL="+f.url+"/",
			"-e", "GITEA__server__OFFLINE_MODE=true", "-e", "GITEA__service__DISABLE_REGISTRATION=true", giteaImage)
		f.prepare(t, func(args ...string) string { return docker(t, append([]string{"exec", f.name}, args...)...) })
		gitea = f
	})
	if gitea == nil {
		t.Fatal("Gitea did not start")
	}
	return gitea
}

// prepare waits for the server and makes a user with a token.
func (f *forge) prepare(t testing.TB, run func(args ...string) string) {
	t.Helper()
	until(t, func() bool {
		resp, err := http.Get(f.url + "/api/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	run("gitea", "admin", "user", "create", "--username", "factory", "--password", random()+random(), "--email", "factory@example.com", "--admin", "--must-change-password=false")
	out := run("gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
	f.token = out[strings.LastIndexAny(out, "\n ")+1:]
}

func (f *forge) api(t testing.TB, method, path string, in, out any) int {
	t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, f.url+"/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "token "+f.token)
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
	return resp.StatusCode
}

// repo makes a repository with n programs that add instead of multiplying, and a test for each.
func (f *forge) repo(t testing.TB, n int) string {
	t.Helper()
	name := "r" + random()
	if c := f.api(t, "POST", "/user/repos", map[string]any{"name": name, "auto_init": true, "default_branch": "main"}, nil); c != 201 {
		t.Fatal("create repo:", c)
	}
	files := []map[string]string{}
	for i := 1; i <= n; i++ {
		for path, text := range map[string]string{
			program(i):                  "#!/bin/sh\necho $(($1 + $2))\n",
			fmt.Sprintf("test%d.sh", i): fmt.Sprintf("#!/bin/sh\n[ \"$(sh times%d.sh 3 4)\" = 12 ] && echo '3 times 4 is 12'\n", i),
		} {
			files = append(files, map[string]string{"operation": "create", "path": path, "content": base64.StdEncoding.EncodeToString([]byte(text))})
		}
	}
	if c := f.api(t, "POST", "/repos/factory/"+name+"/contents", map[string]any{"branch": "main", "message": "add programs", "files": files}, nil); c != 201 {
		t.Fatal("create files:", c)
	}
	return name
}

func program(i int) string { return fmt.Sprintf("times%d.sh", i) }

type pull struct {
	State, Title, Body string
	Head               struct{ Ref string }
}

// seen returns the branches besides main, and every request.
func (f *forge) seen(t testing.TB, repo string) (branches []string, pulls []pull) {
	t.Helper()
	var bs []struct{ Name string }
	if c := f.api(t, "GET", "/repos/factory/"+repo+"/branches?limit=50", nil, &bs); c != 200 {
		t.Fatal("branches:", c)
	}
	for _, b := range bs {
		if b.Name != "main" {
			branches = append(branches, b.Name)
		}
	}
	if c := f.api(t, "GET", "/repos/factory/"+repo+"/pulls?state=all&limit=50", nil, &pulls); c != 200 {
		t.Fatal("pulls:", c)
	}
	return
}

func (f *forge) file(t testing.TB, repo, branch, path string) string {
	t.Helper()
	var c struct{ Content string }
	f.api(t, "GET", "/repos/factory/"+repo+"/contents/"+path+"?ref="+branch, nil, &c)
	b, _ := base64.StdEncoding.DecodeString(c.Content)
	return string(b)
}
