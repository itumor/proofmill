package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

// doctor shows the drift in the plan files that the watch after a merge uses.
func TestDoctorShowsTheDrift(t *testing.T) {
	dir := t.TempDir()
	plan := `{"format_version":"1.2","timestamp":"2026-12-28T17:04:32Z","resource_changes":[{"address":"local_file.page","change":{"actions":["create"]}}]}`
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Dir: dir, Features: map[string]config.Feature{"after_merge": {On: true, Settings: map[string]any{
		"targets": map[string]any{"a/app": []any{map[string]any{"kind": "terraform_state", "ref": "plan.json"}}}}}}}
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	doctor(t.Context(), c, filepath.Join(dir, "data"), true) // this config has other problems
	said, err := os.ReadFile(out.Name())
	if err != nil || !strings.Contains(string(said), "drift of a/app: 1 resource differs from the code in the plan of 2026-12-28T17:04:32Z: local_file.page (no merge is known") {
		t.Errorf("%v:\n%s", err, said)
	}
}
