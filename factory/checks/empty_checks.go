package checks

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

// Probe runs the acceptance checks of a plan as Check, or with together as Together, does it before the change. Both
// find the outcomes under the same keys later. Nothing that is staged in a clone counts.
func (r tests) Probe(ctx context.Context, repos []ports.CheckIn, together bool) ([][]ports.Probed, error) {
	dir, remove, err := scratch.Dir("proofmill-probe-")
	if err != nil {
		return nil, err
	}
	defer remove()
	changes, trees := make([]*change, len(repos)), make([]string, len(repos))
	for i, in := range repos {
		if err := in.Sandbox.Ready(ctx, in.Image); err != nil {
			return nil, err
		}
		if changes[i], err = read(ctx, in.Clone); err != nil {
			return nil, err
		}
		if trees[i], err = changes[i].export(ctx, dir, fmt.Sprintf("base-%d", i), changes[i].base); err != nil {
			return nil, err
		}
	}
	at := func(i int) state {
		c := changes[i]
		return state{id: c.baseID, base: trees[i], broken: func(text string) (string, error) { return c.broken(ctx, dir, text) }}
	}
	if together {
		names, err := folders(repos)
		if err != nil {
			return nil, err
		}
		base := filepath.Join(dir, "base")
		for i, tree := range trees {
			if err := place(base, names[i], tree); err != nil {
				return nil, err
			}
		}
		at = func(i int) state { return sideBySide(ctx, dir, base, names, changes, i) }
	}
	out := make([][]ports.Probed, len(repos))
	for i, in := range repos {
		for _, k := range in.Plan.AcceptanceChecks {
			one, err := r.probe(ctx, in, at(i), k)
			if err != nil {
				return nil, err
			}
			out[i] = append(out[i], one)
		}
	}
	return out, nil
}

// probe is the part of accept that needs no change.
func (r tests) probe(ctx context.Context, in ports.CheckIn, s state, k contract.Check) (ports.Probed, error) {
	one := ports.Probed{Check: k.Name}
	cmd := shell{run: s.start + k.Command}
	inBase := func() (outcome, error) {
		return r.before(s.key(in, cmd), func() (outcome, error) { return r.run(ctx, in, s.base, cmd) })
	}
	was, err := inBase()
	if err == nil {
		was, err = second(was, inBase)
	}
	if err != nil || was.exit != 0 && was.exit != killed {
		return one, err
	}
	can, _, err := r.canFail(ctx, in, s, cmd)
	if err == nil && !can {
		one.Empty = provesNothing(was)
	}
	return one, err
}
