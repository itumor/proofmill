package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/plan/risk"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

func init() {
	ports.Register("deeper_checks", "builtin", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, e.Route.Pack)
		return deeper{r}, err
	})
	// The repo's own rules in .proofmill/policy, for repos without a pack.
	ports.Register("deeper_checks", "conftest", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, []string{"policy"})
		if err == nil {
			r.packs = r.packs[1:] // without the common checks
		}
		return deeper{r}, err
	})
}

// deeper runs policy, plan, manifest, browser and security checks. They come from the pack in this
// program and from .proofmill in the base commit, never from the patch.
type deeper struct{ *runner }

func (r deeper) Check(ctx context.Context, in ports.CheckIn) (out []contract.Evidence, _ contract.Usage, err error) {
	c, err := read(ctx, in.Clone)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	if f := c.trick(); f != "" {
		return []contract.Evidence{failed("file names", "the file name %q can take the place of another file", f)}, contract.Usage{}, nil
	}
	class, why := risk.OfPatch(c.files, c.diff)
	if risk.Rank(class) > risk.Rank(in.Plan.RiskClass) {
		return []contract.Evidence{failed("risk class", "the change belongs to class %s, the plan says %s: %s", class, in.Plan.RiskClass, why)}, contract.Usage{}, nil
	}
	out = append(out, contract.Evidence{Name: "risk class", Result: "passed", Summary: fmt.Sprintf("plan: %s, change: %s", in.Plan.RiskClass, class)})
	dir, remove, err := scratch.Dir("proofmill-checks-")
	if err != nil {
		return nil, contract.Usage{}, err
	}
	defer remove()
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
	approved, err := json.Marshal(in.Plan)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	about := map[string][]byte{"change.diff": c.diff, "added.txt": addedLines(c.diff), "files0": c.names(c.now), "approved.json": approved}
	// The base has no change, so a scan of changed files looks at the same files there.
	before := map[string][]byte{"change.diff": nil, "added.txt": nil, "files0": c.names(c.base), "approved.json": approved}
	moved := c.moved()

	for _, p := range list {
		for i, k := range p.Checks {
			name := p.Name + ": " + k.Name
			if len(k.When) > 0 && !c.has(k.When) {
				continue
			}
			was, err := r.before(fmt.Sprintf("%s\x00%s\x00%s\x00check %d\x00%s\x00%s", c.baseID, in.Image, p.Name, i, approved, before["files0"]), func() (outcome, error) {
				return r.steps(ctx, in, dir, base, p, k, before, nil)
			})
			if err != nil {
				return out, contract.Usage{}, err
			}
			o, err := r.steps(ctx, in, dir, tree, p, k, about, was.out)
			if err != nil {
				return out, contract.Usage{}, err
			}
			e := contract.Evidence{Name: name, Result: "passed", Summary: "no new finding", Log: o.log}
			found := newLines(renamed(was.out["findings"], moved), o.out["findings"])
			open := newLines(nil, o.out["skipped"])
			switch {
			case o.exit != 0 && was.exit != 0 && o.step == 0 && o.exit != packs.Broken: // later steps do not run the repo's files
				e.Result, e.Summary = "skipped", fmt.Sprintf("does not work in this repo: exit code %d, before the change %d", o.exit, was.exit)
			case o.exit != 0:
				e.Result, e.Summary = "failed", fmt.Sprintf("exit code %d, before the change 0", o.exit)
			case len(found) > 0:
				e.Result, e.Summary, e.Log = "failed", clean(fmt.Sprintf("%d new findings, first: %s", len(found), cut(found[0], 200))), clean(strings.Join(found, "\n")+"\n\n"+o.log)
			case len(open) > 0:
				e.Result, e.Summary = "skipped", clean("no new finding, but not everything could be checked: "+cut(strings.Join(open, "; "), 300))
			}
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
		}
	}
	return out, contract.Usage{}, nil
}

// names lists the changed files that are in l, each with a zero byte at its end.
func (c *change) names(l listing) []byte {
	var out []byte
	for _, f := range c.files {
		if l[f] != "" {
			out = append(out, "./"+f+"\x00"...)
		}
	}
	return out
}

// renamed gives the findings "file: text" of a file that moved its new name.
func renamed(findings []byte, moved map[string]string) []byte {
	lines := strings.Split(string(findings), "\n")
	for i, l := range lines {
		if name, rest, ok := strings.Cut(l, ": "); ok && moved[name] != "" {
			lines[i] = moved[name] + ": " + rest
		}
	}
	return []byte(strings.Join(lines, "\n"))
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
		next, err := r.run(ctx, in, tree, shell{image: s.Image, run: s.Run, pack: p.FS, in: files, out: true})
		next.step = i
		if err != nil || next.exit != 0 {
			return next, err
		}
		o = next
	}
	return o, nil
}
