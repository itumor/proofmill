package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDetectPrintsKeyAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // the default data folder is relative
	os.Mkdir("tickets", 0o700)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() (all []string) {
		t.Helper()
		err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			all = append(all, path)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	detected := func(args ...string) (string, error) {
		t.Helper()
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		was := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = was }()
		failed := run(t.Context(), append([]string{"detect"}, args...), nil)
		said, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(said), failed
	}
	write("good.json", `[{"source":"lint","title":"Unused helper"},{"source":"lint","title":"Unused helper"}]`)
	write("bad.json", `[{"source":"rumour","title":"Something"}]`)
	for _, on := range []string{"", "on: false, ", "on: true, "} {
		write("factory.yaml", text+"  detect: { "+on+"sources: [lint] }\n")
		before := files()
		said, err := detected("--findings", "good.json")
		if err != nil || !strings.HasPrefix(said, "detect_") || !strings.HasSuffix(said, "  Unused helper\n") || strings.Count(said, "\n") != 1 {
			t.Errorf("%q: %q, %v", on, said, err)
		}
		if again, _ := detected("--findings", "good.json"); again != said {
			t.Errorf("%q: the second run says %q, the first one %q", on, again, said)
		}
		if said, err := detected("--findings", "bad.json"); said != "" || err == nil || !strings.Contains(err.Error(), "rumour") {
			t.Errorf("%q: %q, %v", on, said, err)
		}
		if after := files(); !slices.Equal(before, after) {
			t.Errorf("%q: files before %v, after %v", on, before, after)
		}
	}
	if _, err := detected(); err == nil || !strings.Contains(err.Error(), "--findings") {
		t.Error(err)
	}
}
