package router

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// labelled is a plant whose ticket has labels. It writes down which profile each step asked for.
type labelled struct {
	*plant
	labels        []string
	asked, worked []string
}

func (d *labelled) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, given, err := d.plant.Ticket(ctx, i)
	t.Labels = d.labels
	return t, given, err
}

func (d *labelled) Worker(role string) (ports.Worker, error) {
	d.asked = append(d.asked, role)
	return d.plant.Worker(role)
}

type bench struct {
	builder
	d *labelled
}

func (b bench) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	b.d.worked = append(b.d.worked, r.Role)
	return b.builder.Run(ctx, r)
}

func (d *labelled) table() {
	d.cfg.Features["model_choice"] = config.Feature{On: true, Settings: map[string]any{"labels": map[string]any{"skill:docs": "docs", "skill:web": "web"}}}
}

func (d *labelled) router(t *testing.T) *Router {
	r := d.plant.router(t)
	r.Intake, r.models, r.writer = d, d, bench{builder{plant: d.plant}, d}
	return r
}

func (d *labelled) run(t *testing.T) Result {
	t.Helper()
	r := d.router(t)
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

func TestLabelConflictStartsNoWorker(t *testing.T) {
	d := &labelled{plant: &plant{}, labels: []string{"skill:web", "factory", "skill:docs"}}
	d.start(t)
	d.table()
	for range 2 { // the ledger keeps no answer, so the second run says the same
		r := d.run(t)
		if r.State != "refused" || !strings.Contains(r.Reason, "skill:docs") || !strings.Contains(r.Reason, "skill:web") {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
	}
	if d.plan.calls != 0 || len(d.asked) != 0 || len(d.worked) != 0 {
		t.Errorf("%d plans, asked for %v, ran %v", d.plan.calls, d.asked, d.worked)
	}
	if n := d.count(t, "job.refused"); n != 2 {
		t.Errorf("%d refusals in the log", n)
	}
	d.labels = []string{"skill:web", "factory"} // a person takes one away
	if r := d.run(t); r.State != "opened" || !slices.Equal(d.worked, []string{"web"}) {
		t.Errorf("%s: %s, ran %v", r.State, r.Reason, d.worked)
	}
}

func TestLabelChoosesWhoWrites(t *testing.T) {
	for name, c := range map[string]struct {
		labels []string
		off    bool
		want   string
	}{
		"mapped":          {labels: []string{"skill:docs"}, want: "docs"},
		"unknown":         {labels: []string{"skill:other"}, want: "writer"},
		"none":            {want: "writer"},
		"without a table": {labels: []string{"skill:docs", "skill:web"}, off: true, want: "writer"},
	} {
		// The second run of the writer repairs what the CI refused.
		d := &labelled{plant: &plant{writes: []string{"one\n", "two\n"}, ci: []string{"failed", "passed"}}, labels: c.labels}
		d.start(t)
		if !c.off {
			d.table()
		}
		r := d.run(t)
		if r.State != "opened" || !slices.Equal(d.worked, []string{c.want, c.want}) || slices.ContainsFunc(d.asked, func(role string) bool { return role != c.want }) {
			t.Errorf("%s: %s %s, asked for %v, ran %v", name, r.State, r.Reason, d.asked, d.worked)
		}
	}
}

// The job that opened the request is over, so the labels come from what it stored.
func TestLabelChoosesWhoSolvesAConflict(t *testing.T) {
	d := &labelled{plant: &plant{writes: []string{"ours\n", "ours\ntheirs\n"}, then: func() {}}, labels: []string{"skill:docs"}}
	clashing(t, d.plant)
	d.table()
	if r := d.run(t); r.State != "opened" {
		t.Fatalf("%s: %s", r.State, r.Reason)
	}
	d.push(t, "main", "x", "theirs\n")
	if _, err := d.log.Append("test", "request.state", "T-1", map[string]any{"repo": "a/app", "url": "plant:1", "state": "open", "conflict": true}); err != nil {
		t.Fatal(err)
	}
	r := d.router(t)
	if err := r.Mend(t.Context(), func() (func(), bool) { return func() {}, true }); err != nil {
		t.Fatal(err)
	}
	if all := r.Results(); len(all) != 1 || all[0].State != "opened" || !slices.Equal(d.worked, []string{"docs", "docs"}) {
		t.Errorf("%+v, ran %v", all, d.worked)
	}
}
