package orchestrator

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/itumor/proofmill/internal/config"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/waittest"
)

// With Again, an issue that appears while a session runs starts before that session ends, and an issue that
// failed for good does not start again.
func TestAgainTakesNewIssues(t *testing.T) {
	for _, tt := range []struct {
		name  string
		tune  func(*config.ServiceConfig)
		again func(first bool) bool
		joins bool
	}{
		{"without the hook", nil, nil, false},
		{"it says no", nil, func(bool) bool { return false }, false},
		{"it says yes", nil, func(bool) bool { return true }, true},
		{"while the first look is left", nil, func(first bool) bool { return first }, true},
		{"no slot is free", func(c *config.ServiceConfig) { c.Agent.MaxConcurrentAgents = 1 }, func(bool) bool { t.Error("asked without a free slot"); return true }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			Again = tt.again
			t.Cleanup(func() { Again = nil }) // it runs after the end of the run
			h := newOnceHarness(t, tt.tune)
			h.tracker.candidates = []domain.Issue{candidate("id-1", "A-1")}
			late := make(chan struct{})
			h.recorders["kind-a"].adapter.runTurnFn = func(ctx context.Context, s domain.Session, p domain.RunTurnParams) (domain.TurnResult, error) {
				if p.Issue.ID == "id-2" {
					close(late)
				} else {
					h.tracker.mu.Lock()
					h.tracker.candidates = append(h.tracker.candidates, candidate("id-2", "A-2"))
					h.tracker.mu.Unlock()
					bound := waittest.HangGuard
					if !tt.joins {
						bound = 200 * time.Millisecond // ten ticks
					}
					if _, ok := waittest.ReceiveWithin(late, bound); !ok && tt.joins {
						t.Error("the new issue waits for the end of the session")
					}
				}
				return domain.TurnResult{SessionID: s.ID, ExitReason: domain.EventTurnCompleted}, nil
			}
			got := runUntilSettled(t, h)
			want := []string{"A-1"}
			if tt.joins {
				want = append(want, "A-2")
			}
			if started := startedWorkspaces(h); !slices.Equal(started, want) || got.Issues != len(want) || got.NotRun != 0 {
				t.Errorf("started %v, want %v: %+v", started, want, got)
			}
		})
	}
}

func TestAgainKnowsTheFirstLook(t *testing.T) {
	a, late := domain.Issue{ID: "a"}, domain.Issue{ID: "late"}
	asked := []bool{}
	Again = func(first bool) bool { asked = append(asked, first); return true }
	t.Cleanup(func() { Again = nil })
	s, state := newOnceState(), NewState(10, 4, 0, nil, AgentTotals{})
	if s.lookAgain(state) {
		t.Error("asked before the single poll")
	}
	s.setCandidates([]domain.Issue{a})
	s.endPoll(false)
	state.Running["a"] = &RunningEntry{}
	if !s.lookAgain(state) || len(s.dispatchInput([]domain.Issue{a, late}, true)) != 1 {
		t.Error("the new issue does not join")
	}
	delete(state.Running, "a")
	state.Running["late"] = &RunningEntry{}
	s.lookAgain(state)
	if got := s.dispatchInput([]domain.Issue{a, late}, true); len(got) != 0 {
		t.Errorf("issues of this run start again: %v", got)
	}
	delete(state.Running, "late")
	if s.lookAgain(state) {
		t.Error("asked although nothing is left")
	}
	if !slices.Equal(asked, []bool{true, false}) {
		t.Errorf("first = %v, want true while a works and false after it", asked)
	}
	if (*onceState)(nil).lookAgain(state) {
		t.Error("a run without once mode looks again")
	}
}
