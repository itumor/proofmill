package afterwards

import (
	"path/filepath"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/autonomy"
	"github.com/sortie-ai/sortie/factory/ports"
)

// A revert takes the trust of the class back, once. A job that a person merged at level propose
// had none.
func TestARevertTakesTrustBack(t *testing.T) {
	for level, want := range map[string]int{"auto": 1, "propose": 0} {
		file := filepath.Join(t.TempDir(), "audit.jsonl")
		log, err := audit.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		s := Session{Env: command.Env{Actor: "test", Config: &config.Config{}}, log: log}
		bare := remoteWith(t, "1", "harmless")
		f := &fakeForge{remotes: map[string]string{"a/one": bare}}
		diff := []byte("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n")
		if _, err := autonomy.Open(s.Record, "r", "code", level, nil, ports.Opened{Job: "T-1", Repo: "a/one", Class: "code", Level: level,
			Request: ports.Request{ID: "1", URL: "u1", Head: "h"}, Patch: diff}, diff); err != nil {
			t.Fatal(err)
		}
		j := job{key: "T-1", requests: []request{{repo: "a/one", id: "1", url: "u1"}}}
		for range 2 {
			if _, err := s.revert(t.Context(), f, j, "it broke", false); err != nil {
				t.Fatal(level, err)
			}
		}
		recs, err := log.Records()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range recs {
			if r.Action == "autonomy.revert" {
				n++
			}
		}
		if n != want {
			t.Errorf("%s: %d records, want %d", level, n, want)
		}
	}
}
