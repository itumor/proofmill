package main

import (
	"strings"
	"testing"
)

// Whoever reports a problem has to name the version.
func TestVersionOfProofmill(t *testing.T) {
	if got := banner("proofmill"); !strings.HasPrefix(got, "proofmill "+Version+" (commit: ") {
		t.Error(got)
	}
	for _, arg := range []string{"version", "--version", "-version"} {
		if code := entry(t.Context(), []string{"proofmill", arg}); code != 0 {
			t.Errorf("%s: exit code %d", arg, code)
		}
	}
}

// The files of a release carry version and system in their names.
func TestNameOfTheProgram(t *testing.T) {
	for name, want := range map[string]bool{
		"proofmill": true, "/usr/local/bin/proofmill": true, "proofmill.exe": true, "./proofmill_0.1.0_linux_amd64": true,
		"sortie": false, "/opt/proofmill/sortie": false, "proofmillion": false,
	} {
		if got := isProofmill(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
