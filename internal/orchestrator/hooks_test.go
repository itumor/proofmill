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

// Two orchestrators work at the same time in one process. Each asks only the hooks of its own context, and none of
// them the variables of the package.
func TestHooksOfTheContext(t *testing.T) {
	First = func(domain.Issue) bool { t.Error("the run asked First of the package"); return false }
	Again = func(bool) bool { t.Error("the run asked Again of the package"); return false }
	Sign = func() { t.Error("the run called Sign of the package") }
	t.Cleanup(func() { First, Again, Sign = nil, nil, nil }) // after the end of both runs

	type side struct {
		h             *runHarness
		first         chan string // the issue that started first
		signs, polled atomic.Int32
		second        chan int // the sessions at the end of the second look
		done          chan struct{}
	}
	both := make(chan struct{}) // closed when both work
	var working atomic.Int32
	begin := func(own string) *side {
		x := &side{h: newOnceHarness(t, func(c *config.ServiceConfig) { c.Agent.MaxConcurrentAgents = 1 }), first: make(chan string, 2), second: make(chan int, 1), done: make(chan struct{})}
		x.h.tracker.candidates = []domain.Issue{candidate("id-1", "A-1"), candidate("id-2", "A-2")}
		x.h.recorders["kind-a"].adapter.runTurnFn = func(_ context.Context, s domain.Session, p domain.RunTurnParams) (domain.TurnResult, error) {
			x.first <- p.Issue.ID
			if working.Add(1) == 2 {
				close(both)
			}
			waittest.Receive(t, both, "the work of the other orchestrator")
			if p.Issue.ID == own { // the other issue waits, so there is another look
				if got := waittest.Receive(t, x.second, "the second look"); got != 1 {
					t.Errorf("the second look tells of %d sessions while the first one works, want 1", got)
				}
			}
			return domain.TurnResult{SessionID: s.ID, ExitReason: domain.EventTurnCompleted}, nil
		}
		ctx := WithHooks(t.Context(), Hooks{
			First: func(i domain.Issue) bool { return i.ID == own },
			Sign:  func() { x.signs.Add(1) },
			Polled: func(running int, waiting []string) {
				n := x.polled.Add(1)
				if other := map[string]string{"id-1": "A-2", "id-2": "A-1"}[own]; n <= 2 && !slices.Equal(waiting, []string{other}) {
					t.Errorf("look %d tells that %v wait for a slot, want %s", n, waiting, other)
				}
				switch {
				case n == 1 && running != 1:
					t.Errorf("the first look tells of %d sessions, want 1", running)
				case n == 2:
					x.second <- running
				}
			},
		})
		go func() {
			defer close(x.done)
			x.h.o.Run(ctx)
		}()
		return x
	}
	one, two := begin("id-1"), begin("id-2")
	for want, x := range map[string]*side{"id-1": one, "id-2": two} {
		waittest.Receive(t, x.done, "the end of a run")
		if got := waittest.Receive(t, x.first, "the first issue"); got != want {
			t.Errorf("%s started first, want %s", got, want)
		}
		if x.signs.Load() == 0 || x.polled.Load() == 0 {
			t.Error("a hook of the context was not called:", x.signs.Load(), x.polled.Load())
		}
	}

	// Without hooks in the context, the variables of the package count.
	s := newOnceState()
	s.takeHooks(t.Context())
	First = func(i domain.Issue) bool { return i.ID == "b" }
	if got := s.firstOnes([]domain.Issue{{ID: "a"}, {ID: "b"}}); !slices.Equal([]string{got[0].ID, got[1].ID}, []string{"b", "a"}) {
		t.Error("First of the package does not count:", got)
	}
}
