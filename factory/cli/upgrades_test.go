package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// The command is for any checkout, so it works without a settings file.
func TestUpgradesNeedsNoSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\nrequire example.com/lib v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := run(t.Context(), []string{"upgrades"}, nil); err != nil {
		t.Error(err)
	}
	if err := run(t.Context(), []string{"overlap"}, nil); err == nil {
		t.Error("a command that needs settings worked without them")
	}
}
