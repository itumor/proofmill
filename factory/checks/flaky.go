package checks

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

const (
	// repeats is how often a test command that failed runs again, in the change and in the base.
	repeats = 3
	// mostRuns is the highest number of runs that the command takes.
	mostRuns = 20
)

func init() {
	command.All["flaky"] = command.Command{Help: "[--runs N] [--image IMAGE] -- CMD: run a test command again and again on the staged files, and say whether the runs agree", Run: flakyCommand}
}

// steady compares runs of the same code: "flaky" when the exit code or the number of passed tests
// differs, otherwise "stable". A run that was killed says something about the machine and not about
// the tests, so it does not count. With fewer than two runs that count there is no verdict.
func steady(runs []outcome) string {
	runs = slices.DeleteFunc(slices.Clone(runs), func(o outcome) bool { return o.exit == killed })
	if len(runs) < 2 {
		return ""
	}
	for _, o := range runs[1:] {
		if o.exit != runs[0].exit || o.passed != runs[0].passed {
			return "flaky"
		}
	}
	return "stable"
}

// codes lists the runs for a summary: the exit codes, and how many tests passed when they are counted.
func codes(runs []outcome, counted bool) string {
	var out []string
	for _, o := range runs {
		s := fmt.Sprint(o.exit)
		if counted {
			s += fmt.Sprintf(" (%d passed)", o.passed)
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

// settle runs a test command that failed again, in the base and in the change, when the setting is on.
// When a run of the change does not fail, the command is flaky: e becomes "skipped", because the runs
// prove nothing. What is compared with it later gets the run that did not fail, and of several the one with
// the fewest passed tests, so that a lucky run sets no mark that the others miss. A command that fails every time in the change stays failed, whatever the base does, and so does one that was
// killed: it had its second run already. The runs in the base are kept, as before keeps the first one.
func (r tests) settle(ctx context.Context, in ports.CheckIn, key, base, tree string, c shell, was, first outcome, e *contract.Evidence, judge func(outcome) (result, summary string)) (outcome, error) {
	if !r.flaky || e.Result != "failed" || first.exit == killed {
		return first, nil
	}
	old, now, good := []outcome{was}, []outcome{first}, -1
	for n := range repeats {
		b, o, err := r.pair(ctx, in, fmt.Sprintf("%s\x00again %d", key, n), base, tree, c)
		if err != nil {
			return first, err
		}
		old, now = append(old, b), append(now, o)
		if result, _ := judge(o); o.exit != killed && result != "failed" && (good < 0 || o.passed < now[good].passed) {
			good = len(now) - 1
		}
	}
	runs := fmt.Sprintf("with the change %s, before the change %s", codes(now, c.passed != ""), codes(old, c.passed != ""))
	before := steady(old)
	switch {
	case good < 0 && before == "flaky":
		e.Summary += "; no run was good, although it is flaky before the change: exit codes " + runs
	case good < 0:
		e.Summary += "; no run was good: exit codes " + runs
	case before == "flaky":
		e.Result = "skipped"
		e.Summary += "; flaky, also before the change: exit codes " + runs
	case before == "":
		e.Result = "skipped"
		e.Summary += "; flaky: exit codes " + runs
	default:
		e.Result = "skipped"
		e.Summary += "; flaky, and it was not before the change, so the change may be the reason: exit codes " + runs
	}
	return now[max(good, 0)], nil
}

func flakyCommand(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("flaky", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the error says it
	n := fs.Int("runs", repeats, "")
	image := fs.String("image", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: flaky [--runs N] [--image IMAGE] -- CMD")
	}
	if *n < 2 || *n > mostRuns {
		return fmt.Errorf("--runs must be from 2 to %d, not %d", mostRuns, *n)
	}
	r, in, err := byHand(ctx, e, *image)
	if err != nil {
		return err
	}
	c, err := read(ctx, in.Clone)
	if err != nil {
		return err
	}
	if f := c.trick(); f != "" {
		return fmt.Errorf("the file name %q can take the place of another file", f)
	}
	dir, remove, err := scratch.Dir("proofmill-flaky-")
	if err != nil {
		return err
	}
	defer remove()
	tree, err := c.export(ctx, dir, "tree", c.now)
	if err != nil {
		return err
	}
	if out, err := git(ctx, in.Clone, nil, nil, "diff", "--name-only"); err == nil && len(out) > 0 {
		fmt.Println("edits that are not staged with git add are left out")
	}
	cmd := shell{run: words(fs.Args()), passed: r.counts()}
	var runs []outcome
	for i := range *n {
		o, err := r.run(ctx, in, tree, cmd) // each run gets its own copy of the tree
		if err != nil {
			return err
		}
		runs = append(runs, o)
		line := fmt.Sprintf("run %d: exit code %d, %d tests passed", i+1, o.exit, o.passed)
		if o.exit == killed {
			line += ", memory or time ran out, so it does not count"
		}
		fmt.Println(line)
	}
	switch steady(runs) {
	case "":
		return errors.New("fewer than two runs count, so nothing can be said")
	case "flaky":
		fmt.Println("flaky")
		return errors.New("the runs of the same code do not agree")
	}
	fmt.Println("stable")
	return nil
}

// byHand prepares a command of a person: the runner and the sandbox of the first route, and the repo of
// the current folder. Without an image it takes the one in which the writer works.
func byHand(ctx context.Context, e command.Env, image string) (*runner, ports.CheckIn, error) {
	in := ports.CheckIn{Image: image}
	env := ports.Env{Config: e.Config, Route: e.Config.Routes[0], Data: e.Data}
	box, ok, err := ports.One[ports.Sandbox](env, "sandbox")
	if err != nil || !ok {
		return nil, in, errors.Join(errors.New("the sandbox is off"), err)
	}
	in.Sandbox = box
	if image == "" {
		models, ok, err := ports.One[ports.Models](env, "model_choice")
		if err != nil || !ok {
			return nil, in, errors.Join(errors.New("model choice is off, so name an image with --image"), err)
		}
		w, err := models.Worker("writer")
		if err != nil {
			return nil, in, fmt.Errorf("there is no writer, so name an image with --image: %w", err)
		}
		in.Image = w.Image
	}
	if err := box.Ready(ctx, in.Image); err != nil {
		return nil, in, err
	}
	root, err := git(ctx, ".", nil, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, in, err
	}
	in.Clone = strings.TrimSpace(string(root))
	env.Settings = e.Config.Feature("tests").Settings
	r, err := newRunner(env, env.Route.Pack)
	return r, in, err
}

// counts is the pattern of a passed test in any of the packs.
func (r *runner) counts() string {
	var out []string
	for _, p := range r.packs {
		for _, k := range p.Tests {
			if k.Passed != "" {
				out = append(out, "("+k.Passed+")")
			}
		}
	}
	return strings.Join(out, "|")
}

// words makes one command for the shell: a single word is a command line, and more are one word each.
func words(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = quote(a)
	}
	return strings.Join(out, " ")
}
