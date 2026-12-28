package router

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/scheduler/ledger"
	"github.com/sortie-ai/sortie/internal/domain"
)

type states struct {
	noForge
	of  map[string]string
	err error
}

func (s states) State(_ context.Context, _, id string) (ports.RequestState, error) {
	if s.of[id] == "" {
		return ports.RequestState{}, errors.Join(s.err, ports.ErrNotFound)
	}
	return ports.RequestState{State: s.of[id]}, s.err
}

// With too many open requests a ticket waits before it costs anything.
func TestOpenRequestsAreLimited(t *testing.T) {
	for name, c := range map[string]struct {
		states map[string]string
		want   string
	}{
		"full":                     {map[string]string{"1": "open", "2": "open"}, "waiting 2 requests wait for a merge"},
		"control: one was merged":  {map[string]string{"1": "merged", "2": "open"}, "failed reached the forge"},
		"control: one was closed":  {map[string]string{"1": "open", "2": "closed"}, "failed reached the forge"},
		"control: one was deleted": {map[string]string{"2": "open"}, "failed reached the forge"},
	} {
		dir := filepath.Join(t.TempDir(), "route")
		book, err := ledger.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"1", "2", "2"} {
			if _, err := book.Opened(ledger.Request{Repo: "a/app", ID: id, Where: ledger.Print("a/app")}); err != nil {
				t.Fatal(err)
			}
		}
		planner := &moody{}
		r := &Router{cfg: &config.Config{Limits: map[string]float64{"open_requests": 2}, Features: map[string]config.Feature{"request": {On: true}}},
			log: audit.Discard(), Intake: &tickets{title: "one"}, planner: planner, gates: &person{yes: true}, forge: states{of: c.states}, ledger: book}
		r.route.To.Repos = []string{"a/app"}
		for range 2 { // a job that failed gives its place back
			r.Do(t.Context(), domain.Issue{Identifier: "T-1"})
			all := r.Results()
			if got := all[len(all)-1]; !strings.HasPrefix(got.State+" "+got.Reason, c.want) {
				t.Errorf("%s: %q %q, want %q", name, got.State, got.Reason, c.want)
			}
		}
		if waits := strings.HasPrefix(c.want, "waiting"); waits != (planner.calls == 0) {
			t.Errorf("%s: %d plans", name, planner.calls)
		}
	}
}

func TestIdleCountsOnlyWithoutAJob(t *testing.T) {
	r, start := &Router{}, time.Now().Add(-time.Hour)
	if r.Idle(start) < time.Hour {
		t.Error("no job yet, and not idle")
	}
	r.busy(1)
	if r.Idle(start) != 0 {
		t.Error("idle while a job works")
	}
	r.busy(-1)
	if d := r.Idle(start); d > time.Minute {
		t.Error("the last job does not count:", d)
	}
}
