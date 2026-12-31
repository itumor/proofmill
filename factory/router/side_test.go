package router

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// beside makes the router of the project with one repo in a factory with the data folder root.
func beside(t *testing.T, root, repo string, forge ports.Forge, limit float64) *Router {
	t.Helper()
	dir := filepath.Join(root, "route-"+filepath.Base(repo))
	book, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := &Router{cfg: &config.Config{Limits: map[string]float64{"open_requests": limit}, Features: map[string]config.Feature{"request": {On: true}}},
		log: audit.Discard(), Intake: &tickets{title: "one"}, planner: &moody{}, gates: &person{yes: true}, forge: forge, ledger: book, data: dir}
	r.route.To.Repos = []string{repo}
	return r
}

func TestSideBySideOpenRequests(t *testing.T) {
	full, passes := "waiting 2 requests wait for a merge", "failed reached the forge"
	for name, c := range map[string]struct {
		mine, theirs string // the state of the open request of each project
		err          error  // of the other forge
		apart        bool   // the projects take turns
		gone         bool   // the other project cannot work with its settings
		want         string
	}{
		"both count":                           {mine: "open", theirs: "open", want: full},
		"one of the other project was merged":  {mine: "open", theirs: "merged", want: passes},
		"one of this project was merged":       {mine: "merged", theirs: "open", want: passes},
		"the other forge is away":              {mine: "open", err: errors.New("503"), want: full},
		"the other project has no router":      {mine: "open", theirs: "merged", gone: true, want: full},
		"control: without the switch it is as": {mine: "open", theirs: "open", apart: true, want: passes},
	} {
		root := t.TempDir()
		one := beside(t, root, "a/app", states{of: map[string]string{"1": c.mine}, repo: new(bool)}, 2)
		two := beside(t, root, "a/two", states{of: map[string]string{"2": c.theirs}, err: c.err}, 2)
		for id, repo := range map[string]string{"1": "a/app", "2": "a/two"} {
			if _, err := one.ledger.Opened(ledger.Request{Repo: repo, ID: id, Where: ledger.Print(repo)}); err != nil {
				t.Fatal(err)
			}
		}
		if s := NewShared(2); !c.apart {
			if s.Join(one); c.gone {
				s.Without(two.data, two.route.To.Repos)
			} else {
				s.Join(two)
			}
		}
		for range 2 { // a job that failed gives its place back
			one.Do(t.Context(), domain.Issue{Identifier: "T-1"})
			all := one.Results()
			if got := all[len(all)-1]; !strings.HasPrefix(got.State+" "+got.Reason, c.want) {
				t.Errorf("%s: %q %q, want %q", name, got.State, got.Reason, c.want)
			}
		}
	}

	// Jobs of all projects begin in the same moment, and each of them opens a request.
	root, s, repos := t.TempDir(), NewShared(3), []string{"a/one", "a/two", "a/three"}
	var got atomic.Int32
	var all sync.WaitGroup
	for _, repo := range repos {
		r := beside(t, root, repo, states{}, 4)
		all.Go(func() {
			s.Join(r) // the others wait for it
			for n := range 3 {
				all.Go(func() {
					ok, err := s.take(t.Context(), r, 4)
					if err != nil {
						t.Error(err)
					} else if ok {
						got.Add(1)
						if _, err := s.opened(r.ledger, ledger.Request{Repo: repo, ID: string(rune('1' + n)), Where: ledger.Print(repo)}, true); err != nil {
							t.Error(err)
						}
					}
				})
			}
		})
	}
	all.Wait()
	book, err := ledger.Open(filepath.Join(root, "route-one"))
	if err != nil {
		t.Fatal(err)
	}
	if list, err := book.Requests(); got.Load() != 4 || err != nil || len(list) != 4 {
		t.Errorf("%d jobs got a place and %d requests are stored, want 4 of each: %v", got.Load(), len(list), err)
	}

	// Two projects list the same ticket: only one of them works on it.
	end, ok := s.begin("T-1", "one")
	if _, second := s.begin("T-1", "two"); !ok || second {
		t.Error("two projects work on one ticket:", ok, second)
	}
	end()
	if _, ok := s.begin("T-1", "two"); !ok {
		t.Error("the ticket stays taken")
	}
	r := beside(t, t.TempDir(), "a/one", states{}, 4)
	r.shared = s
	if r.Do(t.Context(), domain.Issue{Identifier: "T-1"}); r.Results()[0].State != "waiting" || !strings.Contains(r.Results()[0].Reason, "another project works") {
		t.Errorf("%+v", r.Results())
	}
}

// Neither the switch nor the places of a project make new work out of a finished ticket, however the block of the
// scheduler was written before.
// The version of the factory stays the same too, whichever way the plain block was written when its jobs began.
func TestSideBySideKeepsTheSetup(t *testing.T) {
	plain := map[string]config.Feature{"scheduler": {On: true, Settings: map[string]any{"on": true}}}
	side := map[string]config.Feature{"scheduler": {On: true, Settings: map[string]any{"on": true, "side_by_side": true}}}
	for name, c := range map[string]struct{ before, after map[string]config.Feature }{
		"in a plain block":     {plain, side},
		"a new block":          {nil, side},
		"out of a plain block": {side, plain},
		"the block goes away":  {side, nil},
	} {
		r := beside(t, t.TempDir(), "a/one", states{}, 9)
		log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		r.log = log
		r.cfg = &config.Config{Features: c.before}
		was := r.setup()
		if _, err := log.Append("test", "gate.start", "T-1", startRecord{Setup: was}); err != nil {
			t.Fatal(err)
		}
		r.cfg = &config.Config{Features: c.after}
		if is := r.setup(); was == "" || is != was {
			t.Errorf("%s: the setup %q became %q", name, was, is)
		}
		r.cfg = &config.Config{Features: c.after, Limits: map[string]float64{"parallel": 3}}
		if r.setup() == was {
			t.Errorf("%s: control: another limit does not change the setup", name)
		}
	}
	r := beside(t, t.TempDir(), "a/one", states{}, 9)
	r.cfg = &config.Config{Features: plain}
	with := r.setup()
	r.cfg = &config.Config{}
	if r.setup() == with {
		t.Error("control: without a log, the two ways to write the settings have one hash")
	}
}

func TestSideBySideKeepsThePrint(t *testing.T) {
	block := func(more ...any) map[string]config.Feature {
		all := map[string]any{"on": true}
		for i := 0; i < len(more); i += 2 {
			all[more[i].(string)] = more[i+1]
		}
		return map[string]config.Feature{"scheduler": {On: true, Settings: all}}
	}
	files := []any{"a.json"}
	for name, c := range map[string]struct {
		before, after map[string]config.Feature
		parallel      int
		again         bool
	}{
		"a new block":                {nil, block("side_by_side", true), 0, false},
		"a new block that is off":    {nil, block("side_by_side", false), 0, false},
		"in a plain block":           {block(), block("side_by_side", true), 0, false},
		"out of a plain block":       {block("side_by_side", true), block(), 0, false},
		"the block goes away":        {block("side_by_side", true), nil, 0, false},
		"in a block with files":      {block("shared", files), block("shared", files, "side_by_side", true), 0, false},
		"the places of the project":  {nil, nil, 2, false},
		"both":                       {nil, block("side_by_side", true), 3, false},
		"control: another setting":   {nil, block("shared", files), 0, true},
		"control: both and a change": {block("shared", files), block("side_by_side", true), 2, true},
	} {
		r := beside(t, t.TempDir(), "a/one", states{}, 9) // the plan names another repo, so the ticket is refused for good
		do := func(features map[string]config.Feature, parallel int) (state, reason, setup string) {
			r.cfg, r.route.Parallel = &config.Config{Features: features}, parallel
			r.Do(t.Context(), domain.Issue{Identifier: "T-1"})
			all := r.Results()
			return all[len(all)-1].State, all[len(all)-1].Reason, r.setup()
		}
		const known = "not tried again"
		state, reason, was := do(c.before, 0)
		if state != "refused" || strings.Contains(reason, known) {
			t.Fatalf("%s: the first run ended as %s: %s", name, state, reason)
		}
		state, reason, is := do(c.after, c.parallel)
		if state != "refused" || strings.Contains(reason, known) == c.again {
			t.Errorf("%s: the second run ended as %s: %s", name, state, reason)
		}
		if name == "in a block with files" || name == "the places of the project" || name == "a new block" {
			if was == "" || was != is {
				t.Errorf("%s: the setup %q became %q", name, was, is)
			}
		}
	}
}
