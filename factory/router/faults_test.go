package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/fulldisk"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// broken is a plant in which more can go wrong than an error of a step.
type broken struct {
	*plant
	stopAt string // the call in which somebody stops the factory
	stop   func()
	old    int // how often the forge shows the commit before a repair
	was    ports.RequestState
}

func (b *broken) at(step string) error {
	if b.stopAt != step {
		return nil
	}
	b.stop()
	return context.Canceled
}

func (b *broken) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if err := b.at("plan"); err != nil {
		return contract.Plan{}, contract.Usage{}, err
	}
	return b.plant.Plan(ctx, in)
}

func (b *broken) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	if err := b.at("request"); err != nil {
		return ports.Request{}, err
	}
	return b.plant.Open(ctx, in)
}

func (b *broken) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	if err := b.at("ci"); err != nil {
		return ports.RequestState{}, err
	}
	if b.old > 0 && b.was.Head != "" && b.was.Head != b.head() {
		b.old--
		return b.was, nil
	}
	st, err := b.plant.State(ctx, repo, id)
	b.was = st
	return st, err
}

// idle is a writer whose model says nothing: it ends well, and every file is as it was.
type idle struct{ builder }

func (i idle) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	o, err := i.builder.Run(ctx, r)
	return o, errors.Join(err, os.Remove(filepath.Join(r.Result, "x")))
}

type faultCase struct {
	broken
	quiet   bool                                     // the model of the writer says nothing
	around  func(t *testing.T, b *broken, do func()) // the run with the fault, when something has to happen around it
	heal    func(t *testing.T, b *broken)            // before the next run
	writers int                                      // runs of the writer, in both runs together
	also    func(t *testing.T, first, next Result)   // more to look at
}

// Each case of the table that needs no real forge, against the fake ports. The end states come from the table.
func TestFaultTable(t *testing.T) {
	const always = 1000
	away := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	late := errors.New(`Get "/pulls/1": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`)
	well := func(b *broken) {
		b.stopAt, b.intake, b.plan, b.build, b.base, b.find, b.open, b.state = "", step{}, step{}, step{}, step{}, step{}, step{}, step{}
	}
	hook := func(b *broken) string { return filepath.Join(b.repo, "hooks", "pre-receive") }
	cases := map[string]*faultCase{
		"forge-down":      {broken: broken{plant: &plant{open: step{n: always, err: away}}}, writers: 1},
		"forge-slow":      {broken: broken{plant: &plant{state: step{n: 2, err: late}}}, writers: 1},
		"forge-500":       {broken: broken{plant: &plant{state: step{n: always, err: errors.New("GET /pulls/1: 500 Internal Server Error")}}}, writers: 1},
		"forge-429":       {broken: broken{plant: &plant{base: step{n: 2, err: errors.New("GET /repos/a/app: 429 Too Many Requests")}}}, writers: 1},
		"forge-half":      {broken: broken{plant: &plant{find: step{n: 2, err: errors.New("GET /pulls: the answer is not the expected JSON: unexpected end of JSON input")}}}, writers: 1},
		"forge-old-state": {broken: broken{plant: &plant{ci: []string{"failed", "passed"}, writes: []string{"a\n", "b\n"}}, old: 3}, writers: 2},
		"push-cut": {broken: broken{plant: &plant{}}, writers: 1, around: func(t *testing.T, b *broken, do func()) {
			if err := os.WriteFile(hook(b), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			do()
		}, heal: func(t *testing.T, b *broken) { os.Remove(hook(b)) }},
		"answer-lost":   {broken: broken{plant: &plant{open: step{n: 1, err: late}, lost: true}}, writers: 1},
		"model-timeout": {broken: broken{plant: &plant{plan: step{n: 2, err: errors.New("the planner ended with exit code 1; its last call to the model failed: context deadline exceeded")}}}, writers: 1},
		"model-empty": {broken: broken{plant: &plant{}}, quiet: true, writers: 4, also: func(t *testing.T, first, _ Result) {
			if !strings.Contains(first.Reason, "changed nothing") {
				t.Error("the reason:", first.Reason)
			}
		}},
		"model-cut":      {broken: broken{plant: &plant{build: step{n: 2, err: away}, exit: 1}}, writers: 3},
		"model-limit":    {broken: broken{plant: &plant{plan: step{n: always, err: errors.New("the planner ended with exit code 1; its last call to the model failed: the model server answered with status 429: the usage limit is reached")}}}, writers: 1},
		"docker-down":    {broken: broken{plant: &plant{build: step{n: always, err: fmt.Errorf("%w: Docker does not answer", ports.ErrNotStarted)}}}, writers: 5},
		"sandbox-killed": {broken: broken{plant: &plant{build: step{n: 1, err: away}, exit: 137}}, writers: 2},
		"disk-full":      {broken: broken{plant: &plant{}}, writers: 1, around: func(t *testing.T, _ *broken, do func()) { fulldisk.During(t, 0, do) }},
		"killed-in-the-log": {broken: broken{plant: &plant{}, stopAt: "ci"}, writers: 1, heal: func(t *testing.T, b *broken) {
			f, err := os.OpenFile(filepath.Join(b.dir, "audit.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
			if err == nil {
				_, err = f.WriteString(`{"seq":99,"action":"rou`)
				err = errors.Join(err, f.Close())
			}
			if err == nil {
				b.log, err = audit.Open(filepath.Join(b.dir, "audit.jsonl"))
			}
			if err != nil {
				t.Fatal(err)
			}
		}},
		"killed-at-the-plan":    {broken: broken{plant: &plant{}, stopAt: "plan"}, writers: 1},
		"killed-at-the-writer":  {broken: broken{plant: &plant{killAt: 1}}, writers: 2},
		"killed-at-the-request": {broken: broken{plant: &plant{}, stopAt: "request"}, writers: 1},
		"killed-at-the-ci":      {broken: broken{plant: &plant{}, stopAt: "ci"}, writers: 1},
	}
	for name := range cases {
		if !slices.ContainsFunc(Faults, func(f Fault) bool { return f.Name == name && f.Test == "" }) {
			t.Errorf("the table does not have the case %s", name)
		}
	}
	for _, f := range Faults {
		if f.Test != "" {
			continue
		}
		t.Run(f.Name, func(t *testing.T) {
			c := cases[f.Name]
			if c == nil {
				t.Fatal("nothing breaks this")
			}
			if f.Name == "disk-full" && !fulldisk.Alone(t) {
				return
			}
			b := &c.broken
			b.start(t)
			do := func() Result {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				b.stop, b.kill = cancel, cancel
				r := b.router(t)
				r.forge, r.planner = b, b
				if c.quiet {
					r.writer = idle{builder{plant: b.plant}}
				}
				r.Do(ctx, domain.Issue{Identifier: "1"})
				return r.Results()[0]
			}
			var first Result
			if c.around != nil {
				c.around(t, b, func() { first = do() })
			} else {
				first = do()
			}
			if !slices.Contains(strings.Split(f.Run, " or "), first.State) {
				t.Errorf("the run with the fault: %s: %s, want %s", first.State, first.Reason, f.Run)
			}
			well(b)
			if c.heal != nil {
				c.heal(t, b)
			}
			next := do()
			if next.State != f.Next {
				t.Errorf("the next run: %s: %s, want %s", next.State, next.Reason, f.Next)
			}
			if len(b.fed) != c.writers {
				t.Errorf("the writer ran %d times, want %d", len(b.fed), c.writers)
			}
			// The fake forge refuses a second request, so one that is open is the only one.
			if b.opened != (f.Next != "refused") {
				t.Errorf("a request is open: %t", b.opened)
			}
			if _, _, err := audit.Verify(filepath.Join(b.dir, "audit.jsonl"), 0, ""); err != nil {
				t.Error("the audit log:", err)
			}
			if c.also != nil {
				c.also(t, first, next)
			}
		})
	}
}

// A case that another test shows names a test that exists.
func TestFaultsElsewhere(t *testing.T) {
	for _, f := range Faults {
		if f.Test == "" {
			continue
		}
		dir, name, _ := strings.Cut(f.Test, " ")
		files, _ := filepath.Glob(filepath.Join("..", "..", filepath.FromSlash(dir), "*_test.go"))
		if !slices.ContainsFunc(files, func(file string) bool {
			b, _ := os.ReadFile(file)
			return strings.Contains(string(b), "\nfunc "+name+"(t *testing.T)")
		}) {
			t.Errorf("%s: there is no %s", f.Name, f.Test)
		}
	}
}

func TestFaultsCommand(t *testing.T) {
	all, err := faults(nil)
	if err != nil || strings.Count(all, "\n") != len(Faults) {
		t.Errorf("%v\n%s", err, all)
	}
	one, err := faults([]string{"disk-full"})
	if err != nil || strings.Count(one, "\n") != 1 || !strings.Contains(one, "failed; next run: opened") {
		t.Errorf("%v %s", err, one)
	}
	for _, args := range [][]string{{"nope"}, {""}, {"disk-full", "forge-down"}} {
		text, err := faults(args)
		if err == nil || text != "" {
			t.Fatalf("%q: %v %s", args, err, text)
		}
		for _, f := range Faults {
			if !strings.Contains(err.Error(), f.Name) {
				t.Errorf("%q: the error does not name %s", args, f.Name)
			}
		}
	}
}

// The list in the documentation is the table, row by row and nothing more.
func TestFaultsInTheDocumentation(t *testing.T) {
	b, err := os.ReadFile("../../docs/factory/security/crash.md")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, f := range Faults {
		proof := "`factory/router TestFaultTable`"
		if f.Test != "" {
			proof = "`" + f.Test + "`"
		}
		want = append(want, fmt.Sprintf("| `%s` | %s | %s | %s | %s | %s |", f.Name, f.Breaks, f.Run, f.Next, f.Holds, proof))
	}
	if got := regexp.MustCompile("(?m)^\\| `[a-z0-9-]+` \\|.*$").FindAllString(string(b), -1); !slices.Equal(got, want) {
		t.Errorf("the list has to be:\n%s", strings.Join(want, "\n"))
	}
}
