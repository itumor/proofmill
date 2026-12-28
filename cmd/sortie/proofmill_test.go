package main

import "testing"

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
