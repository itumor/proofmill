package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loadKeepBoth(t *testing.T, line string) (*Config, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "factory.yaml")
	text := strings.Replace(baseText, "    pack: [python, ./packs/base]\n", line, 1)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(file)
}

func TestKeepBothLoads(t *testing.T) {
	for line, want := range map[string][]string{
		"":                    nil,
		"    keep_both: []\n": nil,
		"    keep_both: [CHANGELOG.md, docs/..notes.md]\n": {"CHANGELOG.md", "docs/..notes.md"},
	} {
		c, err := loadKeepBoth(t, line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if !slices.Equal(c.Routes[0].KeepBoth, want) {
			t.Errorf("%q: %q", line, c.Routes[0].KeepBoth)
		}
		// Without the list the route reads as before, so finished work keeps its print.
		if b, err := json.Marshal(c.Routes[0]); err != nil || strings.Contains(string(b), "keep_both") != (want != nil) {
			t.Errorf("%q: %s %v", line, b, err)
		}
	}
}

func TestKeepBothRefusesAPathOutsideTheRepo(t *testing.T) {
	for _, path := range []string{"/etc/passwd", "../CHANGELOG.md", "docs/../../CHANGELOG.md", "..", ".", "./CHANGELOG.md", "docs//a.md", "docs/", `..\a.md`} {
		if _, err := loadKeepBoth(t, "    keep_both: [CHANGELOG.md, '"+path+"']\n"); err == nil || !strings.Contains(err.Error(), "keep_both of route 1") {
			t.Errorf("%q: %v", path, err)
		}
	}
	for _, list := range []string{"CHANGELOG.md", "['']", "[2]"} {
		if _, err := loadKeepBoth(t, "    keep_both: "+list+"\n"); err == nil {
			t.Errorf("%s is no list of paths", list)
		}
	}
}
