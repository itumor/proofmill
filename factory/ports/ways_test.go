package ports

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

type named string // the workers of one way

func (n named) Worker(role string) (Worker, error) {
	return Worker{Model: string(n) + " " + role}, nil
}

type box struct {
	name string
	ran  *[]string
}

func (b box) Ready(_ context.Context, image string) error { return errors.New(b.name + " " + image) }
func (b box) Clean() error                                { *b.ran = append(*b.ran, "clean "+b.name); return nil }
func (b box) Run(ctx context.Context, r Run) (Outcome, error) {
	*b.ran = append(*b.ran, b.name+" "+r.Role)
	if r.Role != "" {
		if err := audit.Report(ctx, r.Role, "m", contract.Usage{USD: 1, Measured: true}); err != nil {
			return Outcome{}, err
		}
	}
	return Outcome{Usage: contract.Usage{USD: 1, Measured: true}}, nil
}

// factory has a way "guest" beside the built-in one, for the writer and the planner only.
func factory(t *testing.T, settings map[string]any) (Env, *[]string) {
	t.Helper()
	ran := &[]string{}
	built := config.Built
	config.Built = map[string][]string{}
	t.Cleanup(func() {
		config.Built = built
		clear(providers)
		delete(ways, "guest")
	})
	for _, n := range []string{"builtin", "guest", "silent"} {
		Register("model_choice", n, func(Env) (Models, error) { return named(n), nil })
	}
	for _, n := range []string{"docker", "guest"} {
		Register("sandbox", n, func(Env) (Sandbox, error) { return box{n, ran}, nil })
	}
	Describe("guest", Way{Title: "With a guest", About: "A test.", Estimated: true, Roles: []string{"writer", "planner"}, Sandbox: "guest",
		Needs: func(e Env) []string {
			if e.Settings["ready"] == true {
				return nil
			}
			return []string{"Open the door."}
		}})
	settings["on"] = true
	c := &config.Config{Features: map[string]config.Feature{"model_choice": {On: true, Settings: settings},
		"sandbox": {On: true, Settings: map[string]any{"on": true, "provider": "docker"}}, "review_agent": {On: true, Settings: map[string]any{"on": true}}}}
	return Env{Config: c}, ran
}

func TestOneWayForEachRole(t *testing.T) {
	for name, c := range map[string]struct {
		settings         map[string]any
		writer, reviewer string // the way, and what is wrong
		boxes            string
	}{
		"nothing said (control)": {map[string]any{}, "builtin writer", "builtin reviewer", "docker writer,docker "},
		"for one role":           {map[string]any{"roles": map[string]any{"writer": "guest"}}, "guest writer", "builtin reviewer", "guest writer,docker "},
		"for all":                {map[string]any{"provider": "guest"}, "guest writer", "works only for: writer, planner", "guest writer,docker "},
		"all but one":            {map[string]any{"provider": "guest", "roles": map[string]any{"reviewer": "builtin"}}, "guest writer", "builtin reviewer", "guest writer,docker "},
		"one that does not fit":  {map[string]any{"roles": map[string]any{"reviewer": "guest"}}, "builtin writer", "works only for: writer, planner", "docker writer,docker "},
	} {
		env, ran := factory(t, c.settings)
		m, ok, err := One[Models](env, "model_choice")
		if err != nil || !ok {
			t.Fatal(name, err)
		}
		for role, want := range map[string]string{"writer": c.writer, "reviewer": c.reviewer} {
			w, err := m.Worker(role)
			got := w.Model
			if err != nil {
				got = err.Error()
				if !IsFinal(err) {
					t.Error(name, "tries a role again that can never work")
				}
			}
			if !strings.Contains(got, want) {
				t.Errorf("%s: the %s has %q, want %q", name, role, got, want)
			}
		}
		s, _, err := One[Sandbox](env, "sandbox")
		if err != nil {
			t.Fatal(name, err)
		}
		log, _ := audit.Open(filepath.Join(t.TempDir(), "a.jsonl"))
		ctx, done := audit.Watch(t.Context(), log, "me", "J", 9, 9)
		o, err := s.Run(ctx, Run{Role: "writer"})
		if err != nil {
			t.Fatal(name, err)
		}
		check, _ := s.Run(ctx, Run{})
		done()
		if got := strings.Join(*ran, ","); got != c.boxes {
			t.Errorf("%s: %q", name, got)
		}
		recs, _ := log.Records()
		guest := strings.HasPrefix(c.boxes, "guest")
		if booked := strings.Contains(string(recs[0].Detail), `"estimated":true`); o.Usage.Estimated != guest || booked != guest || check.Usage.Estimated {
			t.Errorf("%s: estimated %v, booked %v, a check %v", name, o.Usage.Estimated, booked, check.Usage.Estimated)
		}
	}
}

func TestTheOtherSandboxIsAskedAndCleaned(t *testing.T) {
	env, ran := factory(t, map[string]any{"roles": map[string]any{"writer": "guest"}})
	s, _, err := One[Sandbox](env, "sandbox")
	if err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]string{"writer": "guest i", "reviewer": "docker i", "": "docker i"} {
		if err := ReadyFor(t.Context(), s, role, "i"); err == nil || err.Error() != want {
			t.Errorf("%q: %v", role, err)
		}
	}
	s.(Cleaner).Clean()
	slices.Sort(*ran)
	if got := strings.Join(*ran, ","); got != "clean docker,clean guest" {
		t.Error(got)
	}
}

func TestReach(t *testing.T) {
	env, _ := factory(t, map[string]any{"provider": "guest", "roles": map[string]any{"reviewer": "builtin", "judge": "silent"}})
	all := Reach(env)
	if len(all) != 3 || all[0].Role != config.EveryRole || all[0].Way.Title != "With a guest" || !slices.Equal(all[0].Missing, []string{"Open the door."}) || len(all[0].Unfit) != 0 {
		t.Fatalf("%+v", all)
	}
	if w := all[1].Way; w.Title != "silent" || !strings.Contains(w.About, "does not describe itself") {
		t.Errorf("%+v", w)
	}
	if w := all[2].Way; !strings.Contains(w.Title, "with a key") || w.Estimated {
		t.Errorf("%+v", w)
	}
	env, _ = factory(t, map[string]any{"provider": "guest", "ready": true})
	if all = Reach(env); len(all) != 1 || len(all[0].Missing) != 0 || len(all[0].Unfit) != 1 || !strings.HasPrefix(all[0].Unfit[0], "The reviewer cannot reach its model with") {
		t.Errorf("the reviewer does not fit: %+v", all)
	}
}
