package router

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

type states struct {
	noForge
	of  map[string]string
	err error
	// repo is true while the forge still shows the repo of a request that is gone. A job that comes further stops at its base.
	repo *bool
}

func (s states) Base(ctx context.Context, repo string) (string, error) {
	if s.repo != nil && *s.repo {
		*s.repo = false
		return "main", nil
	}
	return s.noForge.Base(ctx, repo)
}

func (s states) State(_ context.Context, _, id string) (ports.RequestState, error) {
	if s.of[id] == "" {
		if s.repo != nil {
			*s.repo = true
		}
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
			log: audit.Discard(), Intake: &tickets{title: "one"}, planner: planner, gates: &person{yes: true}, forge: states{of: c.states, repo: new(bool)}, ledger: book}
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

// A token that lost its access gets "not found" for each request and for the repo. That is no news about the
// request: it still takes its place when the token works again.
func TestARequestThatIsOutOfSightStaysOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "route")
	book, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Opened(ledger.Request{Repo: "a/app", ID: "1", Where: ledger.Print("a/app")}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		states map[string]string
		want   string
	}{{nil, "failed"}, {map[string]string{"1": "open"}, "waiting"}} {
		r := &Router{cfg: &config.Config{Limits: map[string]float64{"open_requests": 1}, Features: map[string]config.Feature{"request": {On: true}}},
			log: audit.Discard(), Intake: &tickets{title: "one"}, planner: &moody{}, gates: &person{yes: true}, forge: states{of: c.states}, ledger: book}
		r.route.To.Repos = []string{"a/app"}
		r.Do(t.Context(), domain.Issue{Identifier: "T-1"})
		if got := r.Results()[0]; got.State != c.want {
			t.Errorf("%v: %s %s, want %s", c.states, got.State, got.Reason, c.want)
		}
	}
	if list, err := book.Requests(); err != nil || len(list) != 1 {
		t.Errorf("the open request is forgotten: %v %v", list, err)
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
