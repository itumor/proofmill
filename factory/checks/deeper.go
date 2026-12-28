package checks

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/plan/risk"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/packs"
)

func init() {
	ports.Register("deeper_checks", "builtin", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, e.Route.Pack)
		return deeper{runner: r, risk: true}, err
	})
	// The repo's own rules in .proofmill/policy, for repos without a pack.
	ports.Register("deeper_checks", "conftest", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, []string{"policy"})
		if err == nil {
			r.packs = r.packs[1:] // without the common checks
		}
		return deeper{runner: r}, err
	})
}

// deeper runs policy, plan, manifest, browser and security checks. They come from the pack in this
// program and from .proofmill in the base commit, never from the patch.
type deeper struct {
	*runner
	risk bool
}

func (r deeper) Check(ctx context.Context, in ports.CheckIn) (out []contract.Evidence, _ contract.Usage, err error) {
	c, err := read(ctx, in.Clone)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	if f := c.trick(); f != "" {
		return []contract.Evidence{failed("file names", "the file name %q can take the place of another file", f)}, contract.Usage{}, nil
	}
	if r.risk {
		class, why := risk.OfPatch(c.files, in.Patch)
		if risk.Rank(class) > risk.Rank(in.Plan.RiskClass) {
			return []contract.Evidence{failed("risk class", "the change belongs to class %s, the plan says %s: %s", class, in.Plan.RiskClass, why)}, contract.Usage{}, nil
		}
		out = append(out, contract.Evidence{Name: "risk class", Result: "passed", Summary: fmt.Sprintf("plan: %s, change: %s", in.Plan.RiskClass, class)})
	}
	dir, err := os.MkdirTemp("", "proofmill-checks-")
	if err != nil {
		return nil, contract.Usage{}, err
	}
	defer os.RemoveAll(dir)
	base, err := c.export(ctx, dir, "base", c.base)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	list, err := r.used(c, base)
	if err != nil {
		return append(out, failed("repo checks", "%v", err)), contract.Usage{}, nil
	}
	tree, err := c.export(ctx, dir, "change", c.restored(all(list, func(p packs.Pack) []string { return p.Config }), false))
	if err != nil {
		return nil, contract.Usage{}, err
	}
	var files strings.Builder
	for _, f := range c.files {
		if c.now[f] != "" {
			files.WriteString("./" + f + "\x00")
		}
	}
	about := map[string][]byte{"change.diff": in.Patch, "added.txt": addedLines(in.Patch), "files0": []byte(files.String())}

	for _, p := range list {
		for i, k := range p.Checks {
			name := p.Name + ": " + k.Name
			if len(k.When) > 0 && !c.has(k.When) {
				continue
			}
			// The base has no change, so a scan of changed files looks at the same files there.
			was, err := r.before(fmt.Sprintf("%s\x00%s\x00%s\x00check %d\x00%s", c.baseID, in.Image, p.Name, i, files.String()), func() (outcome, error) {
				return r.steps(ctx, in, dir, base, p, k, map[string][]byte{"change.diff": nil, "added.txt": nil, "files0": []byte(files.String())}, nil)
			})
			if err != nil {
				return out, contract.Usage{}, err
			}
			o, err := r.steps(ctx, in, dir, tree, p, k, about, was.out)
			if err != nil {
				return out, contract.Usage{}, err
			}
			e := contract.Evidence{Name: name, Result: "passed", Summary: "no new finding", Log: o.log}
			if o.exit != 0 {
				e.Result, e.Summary = "failed", fmt.Sprintf("exit code %d, before the change %d", o.exit, was.exit)
			} else if found := newLines(was.out["findings"], o.out["findings"]); len(found) > 0 {
				e.Result, e.Summary, e.Log = "failed", clean(fmt.Sprintf("%d new findings, first: %s", len(found), cut(found[0], 200))), clean(strings.Join(found, "\n"))
			}
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
		}
	}
	return out, contract.Usage{}, nil
}

func cut(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

// steps runs a check. The first step sees the tree, the others only .proofmill-run.
func (r deeper) steps(ctx context.Context, in ports.CheckIn, dir, tree string, p packs.Pack, k packs.Check, about, base map[string][]byte) (outcome, error) {
	var o outcome
	for i, s := range k.Steps {
		if i > 0 {
			var err error
			if tree, err = os.MkdirTemp(dir, "step-"); err != nil {
				return o, err
			}
		}
		files := prefixed("", about)
		for name, b := range prefixed("base/", base) {
			files[name] = b
		}
		for name, b := range prefixed("out/", o.out) {
			files[name] = b
		}
		next, err := r.run(ctx, in, tree, command{image: s.Image, run: s.Run, pack: p.FS, in: files, out: true})
		if err != nil || next.exit != 0 {
			return next, err
		}
		o = next
	}
	return o, nil
}
