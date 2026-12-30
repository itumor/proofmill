package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
)

func TestDetectWriteIsOffByDefault(t *testing.T) {
	calls, posts := 0, 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method == "POST" {
			posts++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"number":1,"html_url":"https://x/1"}`)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	defer s.Close()
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	data, file := filepath.Join(dir, "data"), filepath.Join(dir, "factory.yaml")
	os.Mkdir(data, 0o700)
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := log.Append("a", "job.failed", fmt.Sprintf("a-one-%d", i+1), map[string]any{"result": map[string]string{"reason": "connection refused"}}); err != nil {
			t.Fatal(err)
		}
	}
	// JSON is valid YAML.
	configured := func(detect map[string]any) {
		t.Helper()
		b, err := json.Marshal(map[string]any{"version": 1,
			"connections": map[string]any{"forge": map[string]any{"type": "gitea", "url": s.URL, "path": "a/one", "token": "env:PROOFMILL_TEST_FORGE"}},
			"routes":      []any{map[string]any{"name": "One", "from": map[string]any{"connection": "forge"}, "to": map[string]any{"connection": "forge", "repos": []string{"a/one"}}}},
			"features":    map[string]any{"sandbox": map[string]any{"on": true, "provider": "docker", "image": "alpine", "command": []string{"sh", "work.sh"}}, "detect": detect}})
		if err == nil {
			err = os.WriteFile(file, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	writes := func(args ...string) error {
		return run(t.Context(), append([]string{"--config", file, "--data", data, "detect", "--write"}, args...), nil)
	}
	refused := func(says string, args ...string) {
		t.Helper()
		if err := writes(args...); err == nil || !strings.Contains(err.Error(), says) || calls > 0 {
			t.Errorf("wanted %q: %v, %d calls", says, err, calls)
		}
	}
	repo := map[string]any{"One": map[string]any{"repo": "a/factory"}}
	configured(map[string]any{"own_problems": repo})
	refused("features.detect.on")
	configured(map[string]any{"on": false, "own_problems": repo})
	refused("features.detect.on")
	configured(map[string]any{"on": true, "own_problems": repo})
	refused("--findings", "--findings", "x.json")
	refused("refused", "--role", "viewer")
	refused("no audit log", "--data", filepath.Join(dir, "elsewhere"))
	if err := control.Stop(data, "ann", false); err != nil {
		t.Fatal(err)
	}
	refused("stopped by ann")
	if err := control.Start(data); err != nil {
		t.Fatal(err)
	}
	// Control: without any of these it writes one.
	if err := writes(); err != nil || posts != 1 {
		t.Errorf("%v, %d tickets", err, posts)
	}
	if err := writes(); err != nil || posts != 1 {
		t.Errorf("the second one on a day: %v, %d tickets", err, posts)
	}
	for _, bad := range []string{"", "factory", "a/..", "../a", "a/b?x", "a/b/", "a b/c"} {
		configured(map[string]any{"on": true, "own_problems": map[string]any{"One": map[string]any{"repo": bad}}})
		if err := writes(); err == nil {
			t.Errorf("the repo %q is accepted", bad)
		}
	}
}
