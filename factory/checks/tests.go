// Package checks judges patches: tests (feature 6), review agent (7) and deeper checks (8).
package checks

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

func init() {
	ports.Register("tests", "builtin", func(e ports.Env) (ports.Check, error) {
		r, err := newRunner(e, e.Route.Pack)
		on, _ := e.Settings["scenarios"].(bool)
		again, _ := e.Settings["flaky"].(bool)
		plant, _ := e.Settings["mutants"].(bool)
		return tests{r, on, again, plant}, err
	})
}

// tests runs the checks of the plan, of the packs and of the repo, and then the scenarios of the
// repo, in fresh sandboxes. Test files
// come from the base, so a worker cannot pass by changing them.
//
// The code under test runs in the same sandbox as its tests. Code that is written to deceive can
// still print a false result; the count of passed tests makes that harder, not impossible.
type tests struct {
	*runner
	scenarios bool // whether the scenarios of the repo run
	flaky     bool // whether a test command that failed runs again, to see whether it always fails
	mutants   bool // whether small mistakes are planted into the change, to see whether the checks of the plan notice them
}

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
	dir, remove, err := scratch.Dir("proofmill-tests-")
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
		return []contract.Evidence{failed("repo checks", "%v", err)}, contract.Usage{}, nil
	}
	plays := scenarios(list)
	if bad := r.spoiled(c, plays); len(bad) > 0 {
		return bad, contract.Usage{}, nil
	}
	patterns := testFiles(list)
	edited, added := c.touched(patterns)
	withNew, err := c.export(ctx, dir, "new", c.restored(patterns, true))
	if err != nil {
		return nil, contract.Usage{}, err
	}
	without := withNew
	if len(added) > 0 {
		if without, err = c.export(ctx, dir, "original", c.restored(patterns, false)); err != nil {
			return nil, contract.Usage{}, err
		}
	}
	if len(edited) > 0 {
		out = append(out, contract.Evidence{Name: "changed tests", Result: "skipped",
			Summary: clean("judged with the files of the base, so a person has to read the edits of " + short(edited))})
	}
	note := original(edited)
	var real []string // the checks of the plan that passed

	if !in.Apart {
		ev, ok, err := r.accept(ctx, in, state{id: c.baseID, base: base, now: withNew, note: note, none: "acceptance checks",
			name:   func(check string) string { return "plan: " + check },
			broken: func(text string) (string, error) { return c.broken(ctx, dir, text) }})
		if out = append(out, ev...); err != nil || !ok {
			return out, contract.Usage{}, err
		}
		for i, k := range in.Plan.AcceptanceChecks {
			if ev[i].Result == "passed" {
				real = append(real, k.Command)
			}
		}
	}

	for _, p := range list {
		for i, k := range p.Tests {
			cmd := shell{image: k.Image, run: k.Run, passed: k.Passed, pack: p.FS}
			key := fmt.Sprintf("%s\x00%s\x00%s\x00test %d", c.baseID, in.Image, p.Name, i)
			was, o, err := r.pair(ctx, in, key, base, without, cmd)
			if err == nil && was.cut { // without a count the change could lose tests, and nobody would see it
				err = fmt.Errorf("the sandbox of the tests before the change was killed twice, so there is nothing to compare with: %s", was.log)
			}
			if err != nil {
				return out, contract.Usage{}, err
			}
			// A repo with a test that already fails can still be changed, but a person has to look.
			// Without a count only a command of a pack gets that, because it may not fit the repo.
			old := func(o outcome) bool {
				return was.exit != 0 && o.passed >= was.passed && (k.Passed != "" || p.Name != "repo")
			}
			judge := func(o outcome) (result, summary string) {
				switch {
				case o.exit != 0 && old(o) && lost(o, was) != "":
					return "failed", fmt.Sprintf("a test that passed before the change does not pass now: %s", lost(o, was))
				case o.exit != 0 && old(o):
					return "skipped", fmt.Sprintf("exit code %d, before the change %d; %d tests passed, before the change %d", o.exit, was.exit, o.passed, was.passed)
				case o.exit != 0:
					return "failed", fmt.Sprintf("exit code %d", o.exit)
				case k.Passed == "":
					return "passed", fmt.Sprintf("exit code %d", o.exit)
				case o.passed < was.passed:
					return "failed", fmt.Sprintf("only %d tests passed, before the change %d", o.passed, was.passed)
				case o.passed == 0:
					return "skipped", "no test found"
				}
				return "passed", fmt.Sprintf("%d tests passed, before the change %d", o.passed, was.passed)
			}
			e := contract.Evidence{Name: p.Name + ": " + k.Name, Log: o.log}
			e.Result, e.Summary = judge(o)
			if e.Result == "skipped" && o.exit != 0 { // only old says that
				e.BrokenBefore, e.FailedTests = true, failedNames(cmp.Or(was.failed, o.failed))
			}
			e.Summary += reruns(was, o)
			if o, err = r.settle(ctx, in, key, base, without, cmd, was, o, &e, judge); err != nil {
				return out, contract.Usage{}, err
			}
			e.Summary = clean(e.Summary + note)
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
			if len(added) == 0 {
				continue
			}
			first := o
			inNew := func() (outcome, error) { return r.run(ctx, in, withNew, cmd) }
			if o, err = inNew(); err == nil {
				o, err = second(o, inNew)
			}
			if err != nil {
				return out, contract.Usage{}, err
			}
			judge = func(o outcome) (result, summary string) {
				summary = fmt.Sprintf("exit code %d", o.exit)
				if k.Passed != "" {
					summary = fmt.Sprintf("exit code %d, %d tests passed", o.exit, o.passed)
				}
				if o.exit != 0 {
					if old(first) && o.passed >= first.passed && lost(o, was, first) == "" {
						return "skipped", summary
					}
					return "failed", summary
				} else if o.passed < first.passed {
					return "failed", fmt.Sprintf("only %d tests passed, without the new test files %d", o.passed, first.passed)
				} else if gone := lost(o, was, first); gone != "" {
					return "failed", "a new test file keeps a test from passing that passes without it: " + gone
				} else if k.Passed != "" && o.passed == first.passed && hasTest(added, k.Files) {
					return "skipped", "the new test files bring no test that passes"
				}
				return "passed", summary
			}
			e = contract.Evidence{Name: p.Name + ": " + k.Name + " with the new tests", Log: o.log}
			e.Result, e.Summary = judge(o)
			e.Summary += o.rerun()
			if _, err = r.settle(ctx, in, key, base, withNew, cmd, was, o, &e, judge); err != nil {
				return out, contract.Usage{}, err
			}
			if out = append(out, e); e.Result == "failed" {
				return out, contract.Usage{}, nil
			}
		}
	}
	if in.Baseline {
		e, err := r.sure(ctx, in, c, dir, list, patterns, out)
		if err != nil {
			return out, contract.Usage{}, err
		}
		if out = append(out, e); e.Result == "failed" {
			return out, contract.Usage{}, nil
		}
	}
	played, err := r.play(ctx, in, withNew, plays)
	out = append(out, played...)
	if err != nil || !r.mutants || slices.ContainsFunc(played, func(e contract.Evidence) bool { return e.Result == "failed" }) {
		return out, contract.Usage{}, err
	}
	ev, err := r.planted(ctx, in, c, withNew, patterns, real)
	return append(out, ev...), contract.Usage{}, err
}

// testFiles are the patterns of what comes from the base when tests run.
func testFiles(list []packs.Pack) []string {
	return append(all(list, func(p packs.Pack) []string { return append(p.Restore, p.Config...) }), packs.UsualTests...)
}

// original says in a summary that the edits of these files did not count.
func original(edited []string) string {
	if len(edited) == 0 {
		return ""
	}
	return ", with the original version of " + short(edited)
}

// state is what the acceptance checks of a plan run against: one repo, or all repos of the plan.
type state struct {
	id, base, now string                            // the name of the base, and the folders before and after the change
	start         string                            // what goes before each command
	note          string                            // for each summary
	none          string                            // the name of the failure when no check can fail
	name          func(check string) string         // of the evidence
	broken        func(text string) (string, error) // makes a folder in which nothing works
}

// key names what a command of an acceptance check did in the base.
func (s state) key(in ports.CheckIn, c shell) string {
	return s.id + "\x00" + in.Image + "\x00" + c.run
}

// accept runs the acceptance checks of the plan in in, up to the first one that fails. A regression
// check also fails when it does not pass before the change, and when it would be skipped. ok says that
// none failed and that at least one of them can fail.
func (r tests) accept(ctx context.Context, in ports.CheckIn, s state) (out []contract.Evidence, ok bool, err error) {
	real := 0
	for _, k := range in.Plan.AcceptanceChecks {
		cmd := shell{run: s.start + k.Command}
		was, o, err := r.pair(ctx, in, s.key(in, cmd), s.base, s.now, cmd)
		if err != nil {
			return out, false, err
		}
		e := contract.Evidence{Name: s.name(k.Name), Result: "passed", Summary: clean(fmt.Sprintf("exit code %d, before the change %d%s%s", o.exit, was.exit, reruns(was, o), s.note)), Log: o.log}
		if o.exit != 0 {
			e.Result = "failed"
			return append(out, e), false, nil
		}
		if k.Regression && was.exit != 0 {
			e.Result, e.Summary = "failed", clean(fmt.Sprintf("a regression check has to pass before the change too: exit code %d, before the change %d%s", o.exit, was.exit, s.note))
			return append(out, e), false, nil
		}
		if real++; was.exit == 0 || was.exit == killed {
			can, tried, err := r.canFail(ctx, in, s, cmd)
			if err != nil {
				return out, false, err
			}
			if can && tried > 1 {
				e.Result, e.Summary = "skipped", "says nothing about the change: "+before(was)+", and it does not fail with nonsense in every file"+reruns(was, o)
			} else if !can {
				real--
				e.Result, e.Summary = "skipped", provesNothing(was)+reruns(was, o)
			}
			if k.Regression && e.Result == "skipped" { // it does not show that the behaviour is unchanged
				e.Result, e.Summary = "failed", "a regression check must not be skipped: "+e.Summary
				return append(out, e), false, nil
			}
		}
		out = append(out, e)
	}
	if real == 0 {
		return append(out, failed(s.none, "no check of the plan can fail; every one passes in an empty folder and with nonsense in every file")), false, nil
	}
	return out, true, nil
}

// canFail asks whether a check that passed before the change, or was killed there so that nobody knows, can fail at
// all: with nonsense in every file, and in an empty folder. A check that only the empty folder stops, so that two
// were tried, looks whether a file is there. That is no reason to refuse the change, but it says nothing about it. A
// run that is killed here is no failure of the check.
func (r tests) canFail(ctx context.Context, in ports.CheckIn, s state, cmd shell) (can bool, tried int, err error) {
	for _, text := range []string{nonsense, ""} {
		tried++
		probe := func() (outcome, error) {
			return r.before(s.id+"\x00"+text+"\x00"+in.Image+"\x00"+cmd.run, func() (outcome, error) {
				tree, err := s.broken(text)
				if err != nil {
					return outcome{}, err
				}
				return r.run(ctx, in, tree, cmd)
			})
		}
		none, err := probe()
		if err == nil {
			none, err = second(none, probe)
		}
		if err != nil {
			return false, tried, err
		}
		if none.exit != 0 && none.exit != killed {
			return true, tried, nil
		}
	}
	return false, tried, nil
}

// before says in a summary how a check ended before the change, when that was no failure.
func before(was outcome) string {
	if was.exit == killed {
		return "memory or time ran out before it"
	}
	return "it passes before it"
}

func provesNothing(was outcome) string {
	return "proves nothing: " + before(was) + ", and it does not fail in an empty folder and with nonsense in every file"
}

var testName = regexp.MustCompile(`(?i)(^|[._-])(test|spec)s?[._-][^/]*$`)

// hasTest reports whether a file that a test runner takes has the name of a test, not of a helper.
func hasTest(files, patterns []string) bool {
	return slices.ContainsFunc(files, func(f string) bool {
		return testName.MatchString(path.Base(f)) && packs.Match(f, patterns)
	})
}

const nonsense = ")]}> this is no code <{[(\n"

// broken makes a tree in which nothing works: empty, or the base with text in place of every file.
func (c *change) broken(ctx context.Context, dir, text string) (string, error) {
	to, err := os.MkdirTemp(dir, "broken-")
	if err != nil || text == "" {
		return to, err
	}
	if to, err = c.export(ctx, to, "tree", c.base); err != nil {
		return to, err
	}
	root, err := os.OpenRoot(to) // no symbolic link of the repo leads out of it
	if err != nil {
		return to, err
	}
	defer root.Close()
	for f, line := range c.base {
		if strings.HasPrefix(line, "100") { // a file, not a link or a submodule
			if err := root.WriteFile(f, []byte(text), 0o600); err != nil {
				return to, err
			}
		}
	}
	return to, nil
}
