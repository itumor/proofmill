package checks

import (
	"context"
	"strings"

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

// Solved runs each acceptance check of the plan on two commits of the clone: the last one and the one before a merge.
// Nothing is patched, so both trees are as the target branch had them.
func (r tests) Solved(ctx context.Context, in ports.CheckIn, before string) (out []ports.Compared, err error) {
	if err := in.Sandbox.Ready(ctx, in.Image); err != nil {
		return nil, err
	}
	dir, remove, err := scratch.Dir("proofmill-solved-")
	if err != nil {
		return nil, err
	}
	defer remove()
	c := &change{clone: in.Clone}
	export := func(name, commit string) (id, tree string, err error) {
		b, err := git(ctx, in.Clone, nil, nil, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}")
		if err != nil {
			return "", "", err
		}
		id = strings.TrimSpace(string(b))
		l, err := list(ctx, in.Clone, id)
		if err != nil {
			return "", "", err
		}
		tree, err = c.export(ctx, dir, name, l)
		return id, tree, err
	}
	id, was, err := export("before", before)
	if err != nil {
		return nil, err
	}
	_, now, err := export("now", "HEAD")
	if err != nil {
		return nil, err
	}
	for _, k := range in.Plan.AcceptanceChecks {
		cmd := shell{run: k.Command}
		old, new, err := r.pair(ctx, in, id+"\x00"+in.Image+"\x00"+cmd.run, was, now, cmd)
		if err != nil {
			return nil, err
		}
		one := ports.Compared{Check: k.Name, Before: old.end(), Now: new.end()}
		if out = append(out, one); one.Now == ports.Failed {
			break
		}
	}
	return out, nil
}

// end is what the exit code of a command says.
func (o outcome) end() string {
	switch o.exit {
	case 0:
		return ports.Passed
	case killed:
		return ports.Unclear
	}
	return ports.Failed
}
