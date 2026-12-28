// Package checks judges patches: tests (feature 6), review agent (7) and deeper checks (8).
package checks

import (
	"context"
	"fmt"
	"os"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/packs"
)

func init() {
	ports.Register("tests", "builtin", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, e.Route.Pack)
		return tests{r}, err
	})
}

// tests runs the checks of the plan, of the packs and of the repo in fresh sandboxes. Test files
// come from the base, so a worker cannot pass by changing them.
//
// The code under test runs in the same sandbox as its tests. Code that is written to deceive can
// still print a false result; the count of passed tests makes that harder, not impossible.
type tests struct{ *runner }

func failed(name, format string, a ...any) contract.Evidence {
	return contract.Evidence{Name: name, Result: "failed", Summary: clean(fmt.Sprintf(format, a...))}
}

func (r tests) Check(ctx context.Context, in ports.CheckIn) (out []contract.Evidence, _ contract.Usage, err error) {
	c, err := read(ctx, in.Clone)
	if err != nil {
		return nil, contract.Usage{}, err
	}
	if f := c.trick(); f != "" {
		return []contract.Evidence{failed("file names", "the file name %q can take the place of another file", f)}, contract.Usage{}, nil
	}
	dir, err := os.MkdirTemp("", "proofmill-tests-")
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
		return []contract.Evidence{failed("repo checks", "%v", err)}, contract.Usage{}, nil
	}
	patterns := append(all(list, func(p packs.Pack) []string { return append(p.Restore, p.Config...) }), usualTests...)
	edited, added := c.touched(patterns)
	withNew, err := c.export(ctx, dir, "new", c.restored(patterns, true))
	if err != nil {
		return nil, contract.Usage{}, err
	}
	original := withNew
	if len(added) > 0 {
		if original, err = c.export(ctx, dir, "original", c.restored(patterns, false)); err != nil {
			return nil, contract.Usage{}, err
		}
	}
	if len(edited) > 0 {
		out = append(out, contract.Evidence{Name: "changed tests", Result: "skipped",
			Summary: clean("judged with the files of the base, so a person has to read the edits of " + short(edited))})
	}
	note := func() string {
		if len(edited) > 0 {
			return ", with the original version of " + short(edited)
		}
		return ""
	}

	for _, k := range in.Plan.AcceptanceChecks {
		cmd := command{run: k.Command}
		was, err := r.before(c.baseID+"\x00"+in.Image+"\x00"+k.Command, func() (outcome, error) { return r.run(ctx, in, base, cmd) })
		if err != nil {
			return out, contract.Usage{}, err
		}
		o, err := r.run(ctx, in, withNew, cmd)
		if err != nil {
			return out, contract.Usage{}, err
		}
		e := contract.Evidence{Name: k.Name, Result: "passed", Summary: clean(fmt.Sprintf("exit code %d, before the change %d%s", o.exit, was.exit, note())), Log: o.log}
		if o.exit != 0 {
			e.Result = "failed"
			return append(out, e), contract.Usage{}, nil
		}
		out = append(out, e)
	}

	for _, p := range list {
		for i, k := range p.Tests {
			cmd := command{image: k.Image, run: k.Run, passed: k.Passed, pack: p.FS}
			was, err := r.before(fmt.Sprintf("%s\x00%s\x00%s\x00test %d", c.baseID, in.Image, p.Name, i), func() (outcome, error) { return r.run(ctx, in, base, cmd) })
			if err != nil {
				return out, contract.Usage{}, err
			}
			o, err := r.run(ctx, in, original, cmd)
			if err != nil {
				return out, contract.Usage{}, err
			}
			e := contract.Evidence{Name: p.Name + ": " + k.Name, Result: "passed", Summary: fmt.Sprintf("exit code %d", o.exit), Log: o.log}
			switch {
			case o.exit != 0:
				e.Result = "failed"
			case k.Passed == "":
			case o.passed < was.passed:
				e.Result, e.Summary = "failed", fmt.Sprintf("only %d tests passed, before the change %d", o.passed, was.passed)
			case o.passed == 0:
				e.Result, e.Summary = "skipped", "no test found"
			default:
				e.Summary = fmt.Sprintf("%d tests passed, before the change %d", o.passed, was.passed)
			}
			e.Summary = clean(e.Summary + note())
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
			if len(added) == 0 {
				continue
			}
			if o, err = r.run(ctx, in, withNew, cmd); err != nil {
				return out, contract.Usage{}, err
			}
			e = contract.Evidence{Name: p.Name + ": " + k.Name + " with the new tests", Result: "passed", Summary: fmt.Sprintf("exit code %d", o.exit), Log: o.log}
			if k.Passed != "" {
				e.Summary = fmt.Sprintf("exit code %d, %d tests passed", o.exit, o.passed)
			}
			if o.exit != 0 {
				e.Result = "failed"
			}
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
		}
	}
	return out, contract.Usage{}, nil
}
