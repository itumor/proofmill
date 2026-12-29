package forge

import (
	"errors"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

// Gitea finds a request by both branches. After another branch became the default one, an open
// request must still count, or its ticket fails for ever.
func TestGiteaFindsAnOpenRequestWithAnotherBase(t *testing.T) {
	pull := func(n int, ref string, from int) m {
		return m{"number": n, "state": "open", "html_url": "u", "head": m{"sha": shaA, "ref": ref, "repo_id": from}, "base": m{"ref": "main", "repo_id": 1}}
	}
	f := answers(t, "gitea", m{"GET /repos/o/a/pulls": []m{pull(1, "x", 2), pull(2, "y", 1), pull(3, "x", 1)}})
	if r, err := f.Find(t.Context(), "o/a", "trunk", "x"); err != nil || r.ID != "3" {
		t.Error(r, err)
	}
	if r, err := f.Find(t.Context(), "o/a", "trunk", "z"); !errors.Is(err, ports.ErrNotFound) {
		t.Error("a branch without a request:", r, err)
	}
}
