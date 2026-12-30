package cli

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestPlaces(t *testing.T) {
	none := math.Inf(1)
	for _, x := range []struct {
		parallel       int
		perDay, perJob float64
		want           int
	}{
		{4, 20, 10, 2},
		{4, 29.99, 10, 2},
		{4, 20, 5, 4},
		{4, 1000, 1, 4},
		{4, 20, 0, 4},
		{4, 20, 30, 1},
		{4, 0, 10, 1},
		{4, none, 10, 4},
		{4, 0.3, 0.1, 3},
		{4, 1e300, 1e-300, 4},
		{1_000_000, 20, 10, 2},
	} {
		if got := Places(x.parallel, x.perDay, x.perJob); got != x.want {
			t.Errorf("Places(%d, %v, %v) = %d, want %d", x.parallel, x.perDay, x.perJob, got, x.want)
		}
	}
	for parallel := 1; parallel < 6; parallel++ {
		for _, day := range []float64{0, 0.5, 7, 20, 1e9, none} {
			for _, job := range []float64{0, 0.01, 3, 20, 1e9} {
				if got := Places(parallel, day, job); got < 1 || got > parallel {
					t.Errorf("Places(%d, %v, %v) = %d", parallel, day, job, got)
				}
			}
		}
	}
}

func TestPlacesOfTheSettings(t *testing.T) {
	none := math.Inf(1)
	for _, x := range []struct {
		limits config.Limits
		want   int
		line   string
	}{
		{nil, 4, "parallel: 4"},
		{config.Limits{"usd_per_job": 10}, 4, "parallel: 4"},
		{config.Limits{"scale_parallel": 0, "usd_per_job": 10}, 4, "parallel: 4"},
		{config.Limits{"parallel": none}, 1_000_000, "parallel: none"},
		{config.Limits{"scale_parallel": 1, "usd_per_job": 10}, 2, "parallel: 2 of 4 (budget allows 2)"},
		{config.Limits{"scale_parallel": 1, "usd_per_job": 2}, 4, "parallel: 4 of 4 (budget allows 10)"},
		{config.Limits{"scale_parallel": 1, "usd_per_job": 50}, 1, "parallel: 1 of 4 (budget allows 0)"},
		{config.Limits{"scale_parallel": 1, "usd_per_job": 10, "parallel": none}, 2, "parallel: 2 of none (budget allows 2)"},
		{config.Limits{"scale_parallel": 1}, 4, "parallel: 4 (scale_parallel needs usd_per_job)"},
		{config.Limits{"scale_parallel": 1, "usd_per_job": 10, "usd_per_day": none}, 4, "parallel: 4 (usd_per_day is none)"},
	} {
		c := &config.Config{Limits: x.limits}
		if got := places(c); got != x.want {
			t.Errorf("%v: %d places, want %d", x.limits, got, x.want)
		}
		if got := parallelLine(c); got != x.line {
			t.Errorf("%v: %q, want %q", x.limits, got, x.line)
		}
	}
}

// The orchestrator gets the lower count, also when the setting changes during a run, and the log says so.
func TestPlacesReachTheOrchestrator(t *testing.T) {
	on := &config.Config{Limits: config.Limits{"scale_parallel": 1, "usd_per_job": 10}}
	flow, err := workflow(on, quiet{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		c    *config.Config
		want float64
	}{{on, 2}, {&config.Config{}, 4}, {on, 2}} {
		if err := limit(flow, x.c, 0); err != nil {
			t.Fatal(err)
		}
		if a := agentOf(t, flow); a["max_concurrent_agents"] != x.want || a["max_daily_cost_usd"] != 20.0 {
			t.Error(a, "want", x.want)
		}
	}
	if b, err := json.Marshal(shown(on)); err != nil || !strings.Contains(string(b), `"scale_parallel":true`) || !strings.Contains(string(b), `"usd_per_job":10`) {
		t.Errorf("the log: %s %v", b, err)
	}
	if b, _ := json.Marshal(shown(&config.Config{})); strings.Contains(string(b), "scale_parallel") {
		t.Errorf("the log without the setting: %s", b)
	}
}
