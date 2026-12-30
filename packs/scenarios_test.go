package packs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScenarioList(t *testing.T) {
	p, err := Parse([]byte("scenarios: [.proofmill/scenarios/login.sh, \"e2e/it's here.sh\"]\n"), nil)
	if want := []string{".proofmill/scenarios/login.sh", "e2e/it's here.sh"}; err != nil || !slices.Equal(p.Scenarios, want) {
		t.Fatalf("%q, %v", p.Scenarios, err)
	}
	if p, err := Parse([]byte("restore: [a]\n"), nil); err != nil || len(p.Scenarios) != 0 {
		t.Errorf("without a list: %q, %v", p.Scenarios, err)
	}
	for name, list := range map[string]string{
		"empty":        `[""]`,
		"root":         `["."]`,
		"absolute":     `[/a.sh]`,
		"outside":      `[../a.sh]`,
		"way back":     `[a/../b.sh]`,
		"not clean":    `[./a.sh]`,
		"folder":       `[a/]`,
		"star":         `["a/*.sh"]`,
		"question":     `["a?.sh"]`,
		"class":        `["[ab].sh"]`,
		"backslash":    `['a\b.sh']`,
		"option":       `[-c]`,
		"line end":     `["a\nb.sh"]`,
		"twice":        `[a.sh, b.sh, a.sh]`,
		"not a list":   `{a: b}`,
		"not a string": `[{run: a.sh}]`,
	} {
		if p, err := Parse([]byte("scenarios: "+list+"\n"), nil); err == nil {
			t.Errorf("%s: %q was taken", name, p.Scenarios)
		}
	}

	// A pack is not the place for them.
	dir := t.TempDir()
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("name: mine\n")
	if _, err := Load("", []string{dir}); err != nil {
		t.Fatal("control:", err)
	}
	write("name: mine\nscenarios: [a.sh]\n")
	if _, err := Load("", []string{dir}); err == nil || !strings.Contains(err.Error(), ".proofmill/checks.yaml") {
		t.Errorf("a pack with scenarios: %v", err)
	}
}
