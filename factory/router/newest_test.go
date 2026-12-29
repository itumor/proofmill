package router

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

type byKey struct{ ports.Intake }

func (byKey) Ticket(_ context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: i.Identifier, Title: "t", Author: "ann", URL: "file:" + i.Identifier}, nil, nil
}

// slow plans when it may, says with which settings it was made, and spends 10 US dollars.
type slow struct {
	c          *config.Config
	began, go_ chan string
}

func (s slow) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	s.began <- in.Ticket.Key + " " + s.c.Models["planner"].Model
	<-s.go_
	p, u, err := (&moody{}).Plan(ctx, in)
	u.USD = 10
	return p, u, err
}

// A job keeps the settings that it began with, and the next one gets the new ones.
func TestTheNextJobGetsTheNewSettings(t *testing.T) {
	began, release := make(chan string), make(chan string)
	ports.Register("intake", "newest", func(ports.Env) (ports.Intake, error) { return byKey{}, nil })
	ports.Register("plan", "newest", func(e ports.Env) (ports.Planner, error) { return slow{e.Config, began, release}, nil })
	ports.Register("sandbox", "newest", func(ports.Env) (ports.Sandbox, error) { return struct{ ports.Sandbox }{}, nil })
	ports.Register("gates", "newest", func(ports.Env) (ports.Gates, error) { return &person{yes: true}, nil })
	ports.Register("model_choice", "newest", func(ports.Env) (ports.Models, error) { return struct{ ports.Models }{}, nil })
	ports.Register("request", "newest", func(ports.Env) (ports.Forge, error) { return noForge{}, nil })
	settings := func(model string, usd float64, open float64) *config.Config {
		c := &config.Config{Features: map[string]config.Feature{}, Models: map[string]config.Model{"planner": {Model: model}},
			Limits: map[string]float64{"usd_per_run": usd, "usd_per_day": 1000, "open_requests": open}}
		for _, port := range config.Ports {
			c.Features[port] = config.Feature{}
		}
		for _, port := range []string{"intake", "plan", "sandbox", "gates", "model_choice", "request"} {
			c.Features[port] = config.Feature{On: true, Settings: map[string]any{"on": true, "provider": "newest"}}
		}
		return c
	}
	dir := t.TempDir()
	log, err := audit.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	route := config.Route{}
	route.To.Repos = []string{"a/app"}
	c := settings("old", 5, 2)
	r, err := New(c, route, log, "test", "operator", filepath.Join(dir, "route"))
	if err != nil {
		t.Fatal(err)
	}
	r.Newest = func() *config.Config { return c }
	over := make(chan struct{})
	do := func(key string) {
		go func() { r.Do(context.Background(), domain.Issue{Identifier: key}); over <- struct{}{} }()
	}
	expect := func(want string) {
		t.Helper()
		if got := <-began; got != want {
			t.Errorf("began %q, want %q", got, want)
		}
	}
	do("T-1")
	expect("T-1 old")
	c = settings("new", 100, 2) // looser, while T-1 works
	do("T-2")
	expect("T-2 new")
	do("T-3") // both places are taken, also the one of the job with the old settings
	<-over
	release <- ""
	release <- ""
	<-over
	<-over
	got := map[string]string{}
	for _, res := range r.Results() {
		got[res.Ticket] = res.State + " " + res.Reason
	}
	if !strings.Contains(got["T-1"], "usd_per_run") {
		t.Error("the limit of a job under way got looser:", got["T-1"])
	}
	if !strings.Contains(got["T-2"], "reached the forge") {
		t.Error("the next job has the old limit:", got["T-2"])
	}
	if !strings.Contains(got["T-3"], "open_requests") {
		t.Error("the jobs do not count their requests together:", got["T-3"])
	}
	// Settings that make no provider must not stop the run.
	last := c
	c = settings("bad", 1, 9)
	c.Features["plan"] = config.Feature{}
	do("T-4")
	expect("T-4 new")
	release <- ""
	<-over
	if r.newest().cfg != last {
		t.Error("not the last good settings")
	}
}
