package patch

import "testing"

// Whoever changes these files decides what gitleaks lets through.
func TestGitleaksFilesNeedAPersonInPatch(t *testing.T) {
	for file, want := range map[string]string{".gitleaks.toml": "factory_policy", ".gitleaksignore": "factory_policy", "sub/.GitLeaks.toml": "factory_policy",
		"docs/gitleaks.md": "", ".gitleaks.toml.md": ""} {
		if got := Class([]string{"main.go", file}); got != want {
			t.Errorf("%s: %q, not %q", file, got, want)
		}
	}
}
