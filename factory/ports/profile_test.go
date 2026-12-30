package ports

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
)

// The run of a profile goes the way of its role, and its usage stays with the writer.
func TestARunOfAProfileGoesTheWayOfItsRole(t *testing.T) {
	for role, want := range map[string]string{"": "docker writer", "docs-writer": "guest writer"} {
		env, ran := factory(t, map[string]any{"roles": map[string]any{"docs-writer": "guest"}})
		s, _, err := One[Sandbox](env, "sandbox")
		if err != nil {
			t.Fatal(err)
		}
		log, _ := audit.Open(filepath.Join(t.TempDir(), "a.jsonl"))
		ctx, done := audit.Watch(t.Context(), log, "me", "J", 9, 9)
		o, err := s.Run(ctx, Run{Role: "writer", ModelRole: role})
		done()
		if err != nil || !slices.Equal(*ran, []string{want}) || o.Usage.Estimated != (role != "") {
			t.Errorf("%q: %v %+v %v", role, *ran, o.Usage, err)
		}
	}
}
