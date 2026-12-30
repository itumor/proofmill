package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// The command is for any checkout, so it works without a settings file, and never reads the one of a repo.
func TestUpgradesReadsNoSettings(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":       "module x\n\nrequire (\n\texample.com/lib v1.0.0\n\texample.com/fork v1.2.0\n)\n\nreplace example.com/fork => ../fork\n",
		"factory.yaml": "no settings",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	failed := run(t.Context(), []string{"upgrades"}, nil)
	os.Stdout = was
	b, err := os.ReadFile(out.Name())
	want := "go.mod  example.com/lib  v1.0.0\ngo.mod  example.com/fork  v1.2.0  not upgradable\n"
	if err != nil || failed != nil || string(b) != want {
		t.Errorf("got %v, %v and %q", err, failed, b)
	}
	if err := run(t.Context(), []string{"overlap"}, nil); err == nil {
		t.Error("a command that needs settings worked with a broken file")
	}
}
