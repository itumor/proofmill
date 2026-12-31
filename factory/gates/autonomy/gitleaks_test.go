package autonomy

import "testing"

// Whoever changes these files decides what gitleaks lets through, so no machine merges that.
func TestGitleaksFilesNeedAPersonInAutonomy(t *testing.T) {
	diff := func(file string) []byte {
		return []byte("diff --git a/" + file + " b/" + file + "\nindex 1..2 100644\n--- a/" + file + "\n+++ b/" + file + "\n@@ -1,0 +1,1 @@\n+x\n")
	}
	for _, file := range []string{".gitleaks.toml", ".gitleaksignore", "sub/.GitLeaks.toml"} {
		if got := Detect(diff(file)); got != "factory_policy" {
			t.Errorf("%s: %q", file, got)
		}
	}
	if got := Detect(diff("docs/gitleaks.md")); got == "factory_policy" {
		t.Error("a page about gitleaks:", got)
	}
}
