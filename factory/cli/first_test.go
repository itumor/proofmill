package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Only panel --local goes on without a settings file, and only when there is none at all.
func TestWhoMayStartWithoutAFile(t *testing.T) {
	file, data := filepath.Join(t.TempDir(), "factory.yaml"), t.TempDir()
	call := func(args ...string) error {
		return run(t.Context(), append([]string{"--config", file, "--data", data}, args...), nil)
	}
	for _, args := range [][]string{{"panel"}, {"doctor"}, {"run"}, {"run", "--watch"}, {"panel", "--url", "https://factory.example.com"}} {
		if err := call(args...); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v: %v", args, err)
		}
	}
	// This one passes the missing file and stops at the next mistake.
	if err := call("panel", "--local", "--listen", "127.0.0.1:nowhere"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Error("control:", err)
	}
	for text, want := range map[string]string{"routes: [": "not valid YAML", "": "factory.yaml", "version: 1\n": "factory.yaml"} {
		os.WriteFile(file, []byte(text), 0o600)
		if err := call("panel", "--local", "--listen", "127.0.0.1:nowhere"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q passes for a missing file: %v", text, err)
		}
		if now, _ := os.ReadFile(file); string(now) != text {
			t.Errorf("%q was written over", text)
		}
	}
	os.Remove(file)
	os.WriteFile(filepath.Join(data, "changes.yaml"), []byte("limits: ["), 0o600)
	if err := call("panel", "--local", "--listen", "127.0.0.1:nowhere"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Error("changes without a file:", err)
	}
}
