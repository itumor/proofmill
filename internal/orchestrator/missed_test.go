package orchestrator

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/internal/config"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/waittest"
)

// scriptedFetch answers each candidate fetch by its number, from 1.
type scriptedFetch struct {
	domain.TrackerAdapter
	calls  atomic.Int32
	answer func(call int32) []domain.Issue
}

func (f *scriptedFetch) FetchCandidateIssues(context.Context) ([]domain.Issue, error) {
	return f.answer(f.calls.Add(1)), nil
}

// An issue that waits for a slot starts when it comes free, also when fetches in the meantime came without
// it. One that is gone for good does not start, and the run ends.
func TestOnce_AWaitingIssueSurvivesAFetchWithoutIt(t *testing.T) {
	first, second := candidate("id-1", "A-1"), candidate("id-2", "A-2")
	for name, tt := range map[string]struct {
		later []domain.Issue // what the tracker says from the fourth fetch on
		want  []string
		left  int
	}{
		"back again":    {[]domain.Issue{first, second}, []string{"A-1", "A-2"}, 0},
		"gone for good": {[]domain.Issue{first}, []string{"A-1"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := newOnceHarness(t, func(cfg *config.ServiceConfig) { cfg.Agent.MaxConcurrentAgents = 1 })
			missed := make(chan struct{})
			h.o.trackerAdapter = &scriptedFetch{TrackerAdapter: h.o.trackerAdapter, answer: func(call int32) []domain.Issue {
				switch {
				case call == 1:
					return []domain.Issue{first, second}
				case call == 3: // the slot was taken in the second fetch, and is in this one
					close(missed)
				}
				if call <= 3 {
					return []domain.Issue{first}
				}
				return slices.Clone(tt.later)
			}}
			h.recorders["kind-a"].adapter.runTurnFn = func(_ context.Context, s domain.Session, _ domain.RunTurnParams) (domain.TurnResult, error) {
				if _, ok := waittest.ReceiveWithin(missed, waittest.HangGuard); !ok {
					t.Error("the tracker is not asked again while an issue waits")
				}
				return domain.TurnResult{SessionID: s.ID, ExitReason: domain.EventTurnCompleted}, nil
			}
			got := runUntilSettled(t, h)
			if started := startedWorkspaces(h); !slices.Equal(started, tt.want) || got.NotRun != tt.left {
				t.Errorf("started %v, want %v: %+v", started, tt.want, got)
			}
		})
	}
}

// With a free slot one fetch without the issue is not enough to drop it, and the second one is. A fetch that
// has it starts the count again.
func TestAFreeSlotAsksTwice(t *testing.T) {
	waiting, other := domain.Issue{ID: "id-1"}, domain.Issue{ID: "id-2"}
	s := newOnceState()
	s.setCandidates([]domain.Issue{waiting})
	s.endPoll(false)
	s.deferFor(waiting.ID, deferSlot)
	waits := func() bool { _, ok := s.deferred[waiting.ID]; return ok }

	for range 3 {
		s.dispatchInput([]domain.Issue{other}, false)
	}
	if !waits() {
		t.Fatal("dropped although no slot was free")
	}
	s.dispatchInput([]domain.Issue{other}, true)
	s.dropSlotWaiters() // no session is left
	if !waits() {
		t.Fatal("dropped by one fetch")
	}
	if got := s.dispatchInput([]domain.Issue{waiting}, true); len(got) != 1 {
		t.Fatalf("it is back and does not start: %v", got)
	}
	s.deferFor(waiting.ID, deferSlot) // another issue took the slot
	s.dispatchInput([]domain.Issue{other}, true)
	if !waits() {
		t.Fatal("the fetch that had it does not count")
	}
	if got := s.dispatchInput([]domain.Issue{other}, true); len(got) != 0 || waits() {
		t.Errorf("an issue that is gone still waits: %v", got)
	}
}
