package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/patch"
)

// closedForge is a Gitea with the repo a/two over HTTP. Its requests 1 and 2 are closed, and 3 is open.
type closedForge struct {
	*httptest.Server
	bare string

	mu     sync.Mutex
	writes []string
}

func newClosedForge(t *testing.T) *closedForge {
	t.Helper()
	root := t.TempDir()
	f := &closedForge{bare: filepath.Join(root, "a", "two.git")}
	core, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	repo := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(core)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x"}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A fetch of git is a POST too, and a push begins with a GET.
		fetch := strings.HasSuffix(r.URL.Path, "/git-upload-pack")
		if r.Method != http.MethodGet && !fetch || strings.Contains(r.URL.String(), "git-receive-pack") {
			f.mu.Lock()
			f.writes = append(f.writes, r.Method+" "+r.URL.String())
			f.mu.Unlock()
		}
		if strings.HasPrefix(r.URL.Path, "/a/two.git/") {
			repo.ServeHTTP(w, r)
			return
		}
		pull := func(id, state string) {
			json.NewEncoder(w).Encode(map[string]any{"number": json.Number(id), "state": state, "html_url": f.URL + "/a/two/pulls/" + id})
		}
		switch path := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/a/two"); path {
		case "":
			fmt.Fprint(w, `{"default_branch":"main","permissions":{"push":true}}`)
		case "/pulls":
			fmt.Fprint(w, "[]")
		case "/pulls/1", "/pulls/2":
			pull(filepath.Base(path), "closed")
		case "/pulls/3":
			pull("3", "open")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)

	work := filepath.Join(root, "work")
	run := func(dir string, env []string, args ...string) {
		t.Helper()
		if _, err := patch.Git(t.Context(), dir, env, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(root, nil, "init", "-q", "--bare", "-b", "main", f.bare)
	run(f.bare, nil, "config", "http.receivepack", "true")
	run(root, nil, "init", "-q", "-b", "main", work)
	person := []string{"GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_EMAIL=t@localhost"}
	run(work, person, "commit", "-q", "--allow-empty", "-m", "first")
	run(work, nil, "push", "-q", f.bare, "HEAD:refs/heads/main")
	run(work, nil, "commit", "-q", "--allow-empty", "-m", "by the factory")
	for _, name := range []string{"T-1", "T-3", "unknown"} {
		run(work, nil, "push", "-q", f.bare, "HEAD:refs/heads/proofmill/"+name)
	}
	run(work, person, "commit", "-q", "--allow-empty", "-m", "by a person")
	run(work, nil, "push", "-q", f.bare, "HEAD:refs/heads/proofmill/T-2")
	return f
}

func (f *closedForge) refs(t *testing.T) string {
	t.Helper()
	b, err := patch.Git(t.Context(), f.bare, nil, nil, "for-each-ref")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// capture gives the exit code and what the command printed.
func capture(t *testing.T, args ...string) (int, string) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	code := Main(t.Context(), args, nil)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(b)
}

func TestCleanupListsAndWritesNothing(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	f := newClosedForge(t)
	dir := t.TempDir()
	file, data := filepath.Join(dir, "factory.yaml"), filepath.Join(dir, "data")
	conf := strings.Replace(text, `type: gitea, url: "http://127.0.0.1:1"`, `type: gitea, url: "`+f.URL+`"`, 1)
	if err := os.WriteFile(file, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, out := capture(t, "--config", file, "--data", data, "cleanup"); code != 1 || out != "" {
		t.Errorf("without an audit log: exit code %d\n%s", code, out)
	}
	if _, err := os.Stat(data); err == nil {
		t.Error("the question made a data folder")
	}

	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "2", "3"} {
		if _, err := log.Append("x", "plan", "T-"+id, map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "a/two"}}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append("x", "job.opened", "T-"+id, map[string]any{"result": map[string]any{"requests": []string{f.URL + "/a/two/pulls/" + id}}}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	refs := f.refs(t)

	for _, args := range [][]string{
		{"--config", file, "--data", data, "cleanup"},
		{"cleanup", "--config", file, "--data", data}, // flags may stand behind it
	} {
		code, out := capture(t, args...)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if code != 0 || len(lines) != 2 ||
			lines[0] != "candidate  a/two  proofmill/T-1  "+f.URL+"/a/two/pulls/1" ||
			!strings.HasPrefix(lines[1], "kept       a/two  proofmill/T-2  "+f.URL+"/a/two/pulls/2  commit ") || !strings.HasSuffix(lines[1], " is by somebody else") {
			t.Errorf("%q: exit code %d\n%s", args, code, out)
		}
	}
	if code, out := capture(t, "--config", file, "--data", data, "cleanup", "everything"); code != 1 || out != "" {
		t.Errorf("a word that it does not know: exit code %d\n%s", code, out)
	}

	if len(f.writes) > 0 {
		t.Error("the forge got writes:", f.writes)
	}
	if now := f.refs(t); now != refs {
		t.Errorf("the branches changed:\n%s\nbefore\n%s", now, refs)
	}
	after, err := os.ReadFile(audit.File(data))
	if err != nil || !bytes.Equal(after, before) {
		t.Error("the audit log changed:", err)
	}
	if list, err := os.ReadDir(data); err != nil || len(list) != 1 {
		t.Errorf("the data folder has something new: %v %v", list, err)
	}

	// The control: this forge takes a delete, and the test sees it.
	if _, err := patch.Git(t.Context(), f.bare, nil, nil, "push", "-q", f.URL+"/a/two.git", ":refs/heads/proofmill/T-1"); err != nil {
		t.Fatal(err)
	}
	if len(f.writes) == 0 || f.refs(t) == refs {
		t.Error("the test does not see a write:", f.writes)
	}
}
