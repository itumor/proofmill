package router

import (
	"context"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/patch"
)

// Hidden are the scenarios of a clone that its writer does not get. A replay needs them, because it does a job
// outside of a router.
type Hidden struct{ u unit }

// Hide takes the hidden scenarios out of a clone. Without the setting it changes nothing.
func Hide(ctx context.Context, c *config.Config, clone string) (*Hidden, error) {
	list, err := (&job{Router: &Router{cfg: c}}).scenarios(ctx, clone, "HEAD")
	h := &Hidden{unit{clone: clone, hidden: list}}
	if err != nil {
		return nil, err
	}
	return h, h.u.conceal(clone)
}

// Guide is the guide of the packs, with a note when scenarios are hidden.
func (h *Hidden) Guide(text string) string { return h.u.guided(text) }

// Restore puts the scenarios back into the answer of the writer and into the clone.
func (h *Hidden) Restore(ctx context.Context, tree string) error {
	if len(h.u.hidden) == 0 {
		return nil
	}
	if err := h.u.reveal(ctx, tree); err != nil {
		return err
	}
	_, err := patch.Git(ctx, h.u.clone, nil, nil, "reset", "--quiet", "--hard", "HEAD")
	return err
}
