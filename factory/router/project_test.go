package router

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// dear plans for 2 US dollars.
type dear struct{}

func (dear) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p, u, err := (&moody{}).Plan(ctx, in)
	u.USD, u.Measured = 2, true
	return p, u, err
}

func TestProjectDayCap(t *testing.T) {
	ports.Register("intake", "capped", func(ports.Env) (ports.Intake, error) { return byKey{}, nil })
	ports.Register("plan", "capped", func(ports.Env) (ports.Planner, error) { return dear{}, nil })
	ports.Register("sandbox", "capped", func(ports.Env) (ports.Sandbox, error) { return struct{ ports.Sandbox }{}, nil })
	ports.Register("gates", "capped", func(ports.Env) (ports.Gates, error) { return &person{yes: true}, nil })
	ports.Register("model_choice", "capped", func(ports.Env) (ports.Models, error) { return struct{ ports.Models }{}, nil })
	ports.Register("request", "capped", func(ports.Env) (ports.Forge, error) { return noForge{}, nil })
	settings := func(limits config.Limits) *config.Config {
		c := &config.Config{Features: map[string]config.Feature{}, Limits: limits}
		for _, port := range config.Ports {
			c.Features[port] = config.Feature{}
		}
		for _, port := range []string{"intake", "plan", "sandbox", "gates", "model_choice", "request"} {
			c.Features[port] = config.Feature{On: true, Settings: map[string]any{"on": true, "provider": "capped"}}
		}
		return c
	}
	dir := t.TempDir()
	log, err := audit.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	c := settings(nil)
	project := func(name, folder string) *Router {
		route := config.Route{Name: name}
		route.From.Connection, route.To.Repos = "files", []string{"a/app"}
		r, err := New(c, route, log, "test", "operator", filepath.Join(dir, folder))
		if err != nil {
			t.Fatal(err)
		}
		r.Newest = func() *config.Config { return c }
		return r
	}
	do := func(r *Router, key, want string) {
		t.Helper()
		r.Do(t.Context(), domain.Issue{Identifier: key})
		all := r.Results()
		if got := all[len(all)-1]; got.Ticket != key || !strings.Contains(got.Reason, want) {
			t.Errorf("%s: %s %q, want %q", key, got.State, got.Reason, want)
		}
	}
	shop, unnamed := project("Shop", "one"), project("", "two")
	const goes, capped = "reached the forge", "(usd_per_project_day)"
	do(shop, "S-1", goes)
	do(shop, "S-2", goes) // without a cap nothing stops
	c = settings(config.Limits{"usd_per_project_day": 3})
	do(shop, "S-3", capped) // the newest settings count, under the same name
	do(unnamed, "O-1", goes)
	do(unnamed, "O-2", capped)

	recs, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	used, refused := map[string]float64{}, map[string]bool{}
	for _, r := range recs {
		var s audit.ProjectSpend
		if r.Action == "usage" && json.Unmarshal(r.Detail, &s) == nil {
			used[s.Project] += s.Usage.USD
		}
		if r.Action == "job.failed" && strings.Contains(string(r.Detail), capped) {
			refused[r.Job] = true
		}
	}
	if len(used) != 2 || used["Shop"] != 4 || used["files to a/app"] != 4 || len(refused) != 2 || !refused["S-3"] || !refused["O-2"] {
		t.Error("records:", used, refused)
	}
}
