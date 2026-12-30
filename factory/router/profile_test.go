package router

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// special plans with a profile, and remembers whose worker was asked for and what the writer ran with.
type special struct {
	*plant
	profile string
	err     error
	roles   []string
	runs    []ports.Run
}

func (s *special) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, u, err := s.plant.Plan(ctx, in)
	if p.Profile = s.profile; s.err != nil {
		err = s.err
	}
	return p, u, err
}

func (s *special) Worker(role string) (ports.Worker, error) {
	s.roles = append(s.roles, role)
	return ports.Worker{Image: "i", Model: role}, nil
}

type watchedWriter struct {
	builder
	*special
}

func (w watchedWriter) Ready(context.Context, string) error { return nil }
func (w watchedWriter) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	w.runs = append(w.runs, r)
	return w.builder.Run(ctx, r)
}

func TestJobProfile(t *testing.T) {
	_, unlisted := (&config.Config{}).ProfileRole("handbook")
	for name, c := range map[string]struct {
		table   map[string]any
		profile string
		err     error  // of the planner
		role    string // empty: refused
		run     string // the second role of the run
	}{
		"no table, no name":     {nil, "", nil, "writer", ""},
		"a table, no name":      {map[string]any{"docs": "docs-writer"}, "", nil, "writer", ""},
		"a listed name":         {map[string]any{"docs": "docs-writer"}, "docs", nil, "docs-writer", "docs-writer"},
		"an unlisted name":      {map[string]any{"docs": "docs-writer"}, "handbook", nil, "", ""},
		"a name, no table":      {nil, "handbook", nil, "", ""},
		"a role without models": {map[string]any{"handbook": "nowhere"}, "handbook", nil, "", ""},
		"the planner refuses":   {nil, "", ports.Final(fmt.Errorf("refused: %w", unlisted)), "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := &plant{cfg: &config.Config{Models: map[string]config.Model{"docs-writer": {}}}}
			p.start(t)
			p.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"profiles": c.table}}
			s := &special{plant: p, profile: c.profile, err: c.err}
			r := p.router(t)
			r.planner, r.models, r.writer = s, s, watchedWriter{builder{plant: p}, s}
			r.Do(context.Background(), domain.Issue{Identifier: "1"})
			res := r.Results()[0]
			if c.role == "" {
				if res.State != "refused" || !strings.Contains(res.Reason, "handbook") || len(s.roles)+len(s.runs) != 0 {
					t.Errorf("%+v, asked for %q, %d runs", res, s.roles, len(s.runs))
				}
				return
			}
			if res.State != "opened" || !slices.Equal(s.roles, []string{c.role}) || len(s.runs) != 1 {
				t.Fatalf("%+v, asked for %q, %d runs", res, s.roles, len(s.runs))
			}
			if run := s.runs[0]; run.Role != "writer" || run.ModelRole != c.run || run.Plan.Profile != c.profile {
				t.Errorf("%q %q %q", run.Role, run.ModelRole, run.Plan.Profile)
			}
		})
	}
}

// A plan can wait for days, and a repair goes on after a restart. The table of today counts.
func TestAProfileThatIsGoneStartsNoWriter(t *testing.T) {
	p := &plant{}
	p.start(t)
	s := &special{plant: p}
	r := p.router(t)
	r.models, r.writer = s, watchedWriter{builder{plant: p}, s}
	j := &job{Router: r, top: r, plan: contract.Plan{Profile: "handbook"}}
	state, err := j.write(context.Background(), &unit{repo: "a/app"}, "", false)
	if state != "refused" || err == nil || !strings.Contains(err.Error(), "handbook") || len(s.roles)+len(s.runs) != 0 {
		t.Error(state, err, s.roles, len(s.runs))
	}
}

// A label comes from a person, so it counts more than the profile that a plan proposes.
func TestALabelBeatsTheProfileOfAPlan(t *testing.T) {
	for label, want := range map[string]string{"docs": "docs-writer", "none": "web-writer"} {
		j := &job{Router: &Router{cfg: &config.Config{
			Models: map[string]config.Model{"writer": {}, "docs-writer": {}, "web-writer": {}},
			Features: map[string]config.Feature{"model_choice": {On: true, Settings: map[string]any{
				"labels": map[string]any{"docs": "docs-writer"}, "profiles": map[string]any{"web": "web-writer"}}}},
		}}}
		s := &special{plant: &plant{}}
		j.models, j.plan.Profile = s, "web"
		var err error
		if j.profile, err = j.cfg.Writer([]string{label}); err != nil {
			t.Fatal(err)
		}
		if w, err := j.worker(); err != nil || w.Model != want {
			t.Errorf("label %s: %q, %v; want %s", label, w.Model, err, want)
		}
	}
}
