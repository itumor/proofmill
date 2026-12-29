package afterwards

import (
	"path/filepath"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	_ "github.com/itumor/proofmill/factory/gates"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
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
		s := Session{Env: command.Env{Actor: "test", Config: &config.Config{Routes: []config.Route{{Autonomy: level}}}}, log: log}
		bare := remoteWith(t, "1", "harmless")
		f := &fakeForge{remotes: map[string]string{"a/one": bare}}
		diff := []byte("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n")
		if _, err := autonomy.Open(s.Record, "r", "", "code", level, nil, ports.Opened{Job: "T-1", Repo: "a/one", Class: "code", Level: level,
			Request: ports.Request{ID: "1", URL: "u1", Head: "h"}, Patch: diff}, diff, nil); err != nil {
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

// "gate.start" begins a run of a job. A look at a finished job must not make it look like a
// running one in the panel and in the traces.
func TestTheRightToRevertIsNoStartOfTheJob(t *testing.T) {
	e := command.Env{Actor: "test", Role: "operator", Data: t.TempDir(), Config: &config.Config{Dir: t.TempDir(),
		Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}}, Routes: make([]config.Route, 1)}}
	s, err := Open(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Allowed(s.RouteEnv(0), "T-1", "start"); err != nil {
		t.Fatal(err)
	}
	recs, err := s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	if last := recs[len(recs)-1]; last.Action != "gate.follow_up" || last.Job != "T-1" {
		t.Errorf("%+v", last)
	}
}
