package risk

import "testing"

// Whoever changes these files decides what gitleaks lets through.
func TestGitleaksFilesNeedAPersonInRisk(t *testing.T) {
	for _, file := range []string{".gitleaks.toml", ".gitleaksignore", "sub/.GitLeaks.toml"} {
		if got := OfFile(file); got != "factory_policy" {
			t.Errorf("%s: %q", file, got)
		}
		if got, _ := OfPatch([]string{file}, []byte(diff(file, "", "x"))); got != "factory_policy" {
			t.Errorf("a patch of %s: %q", file, got)
		}
	}
	if got := OfFile("docs/gitleaks.md"); got == "factory_policy" {
		t.Error("a page about gitleaks:", got)
	}
}
