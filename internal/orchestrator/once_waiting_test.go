package orchestrator

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/internal/config"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/waittest"
)

func askEvery(t *testing.T, d time.Duration) {
	t.Helper()
	old := AskEvery
	AskEvery = d
	t.Cleanup(func() { AskEvery = old })
}

// An issue that waits for another one gets a session again and again while a session works, also past max_sessions, and
// its last outcome counts. One that failed gets no second session.
func TestOnce_AsksAWaitingIssueAgain(t *testing.T) {
	askEvery(t, 20*time.Millisecond)
	var mu sync.Mutex
	turns, waits := map[string]int{}, map[string]bool{}
	Waits = func(identifier string) bool {
		mu.Lock()
		defer mu.Unlock()
		return waits[identifier]
	}
	t.Cleanup(func() { Waits = nil })
	h := newOnceHarness(t, func(c *config.ServiceConfig) { c.Agent.MaxSessions = 1 })
	h.tracker.candidates = []domain.Issue{candidate("id-1", "WORKS"), candidate("id-2", "WAITS"), candidate("id-3", "FAILS")}
	started, used := make(chan struct{}), map[string]int{} // used is only touched below the lock of the store
	h.recorders["kind-a"].adapter.runTurnFn = func(ctx context.Context, s domain.Session, p domain.RunTurnParams) (domain.TurnResult, error) {
		mu.Lock()
		turns[p.Issue.Identifier]++
		n := turns[p.Issue.Identifier]
		waits[p.Issue.Identifier] = p.Issue.Identifier == "WAITS" && n < 3
		mu.Unlock()
		refused := &domain.AgentError{Kind: domain.ErrTurnRefused, Err: errors.New("not now")}
		switch {
		case p.Issue.Identifier == "WORKS":
			if _, ok := waittest.ReceiveWithin(started, waittest.HangGuard); !ok {
				t.Error("the issue that waited does not start while the other session works")
			}
		case p.Issue.Identifier == "WAITS" && n == 3:
			close(started)
		default: // the session is in the run history now, so max_sessions holds the issue
			h.store.mu.Lock()
			used[p.Issue.ID] = n
			h.store.budgetExhaustedIDs = maps.Clone(used)
			h.store.mu.Unlock()
			return domain.TurnResult{}, refused
		}
		return domain.TurnResult{SessionID: s.ID, ExitReason: domain.EventTurnCompleted}, nil
	}
	got := runUntilSettled(t, h)
	mu.Lock()
	defer mu.Unlock()
	if turns["WAITS"] != 3 || turns["FAILS"] != 1 || turns["WORKS"] != 1 {
		t.Errorf("the sessions: %v", turns)
	}
	if got.Issues != 3 || !slices.Equal(got.NotSucceeded, []string{"FAILS"}) {
		t.Errorf("%+v", got)
	}
}

// waitingState is a run after its poll, in which the issue w only waits and the issue a works.
func waitingState() (s *onceState, state *State, now time.Time, only map[string]bool) {
	only = map[string]bool{"W": true}
	s, state = newOnceState(), NewState(10, 4, 0, nil, AgentTotals{})
	s.hooks = &Hooks{Waits: func(identifier string) bool { return only[identifier] }}
	s.setCandidates([]domain.Issue{{ID: "a"}, {ID: "w"}})
	s.endPoll(false)
	s.ended("w", "W")
	state.Running["a"] = &RunningEntry{Identifier: "A"}
	return s, state, time.Now().Add(AskEvery), only
}

func TestOnce_WhenAWaitingIssueIsDue(t *testing.T) {
	due := func(s *onceState, state *State, now time.Time) bool { s.findDue(state, now); return s.asks("w") }

	s, state, now, only := waitingState()
	if due(s, state, now.Add(-AskEvery/2)) || !due(s, state, now) || !s.pollNeeded() {
		t.Error("it is not asked once after AskEvery")
	}
	state.Running["b"] = &RunningEntry{Identifier: "B"}
	only["A"], only["B"] = true, true // both only ask themselves
	if due(s, state, now) || s.pollNeeded() {
		t.Error("issues that wait keep each other alive")
	}
	delete(only, "B")
	if !due(s, state, now) {
		t.Error("a session that got past its wait is no work")
	}
	state.MaxConcurrentAgents = 2
	if due(s, state, now) {
		t.Error("it is asked without a free slot")
	}

	s, state, now, _ = waitingState()
	state.Claimed["w"] = struct{}{}
	if due(s, state, now) {
		t.Error("it is asked while it has a session")
	}
	delete(state.Claimed, "w")
	s.hooks.Ask = func() bool { return false }
	if due(s, state, now) {
		t.Error("it is asked although Ask says no")
	}
	s.hooks.Ask = nil
	delete(state.Running, "a")
	if due(s, state, now) || !s.settled(state) {
		t.Error("an issue that waits keeps the run alive")
	}

	// With many of them, each one is asked less often, but not for ever.
	s, state, now, only = waitingState()
	for _, r := range "bcdefghijklmnopqrstuv" {
		only[string(r)] = true
		s.ended(string(r), string(r))
	}
	if due(s, state, now.Add(3*AskEvery)) || !due(s, state, now.Add(4*AskEvery)) {
		t.Error("22 issues are not asked every 4.4 times AskEvery")
	}
	for i := range 100 {
		id := "more" + string(rune('A'+i))
		only[id] = true
		s.ended(id, id)
	}
	if !due(s, state, now.Add(4*AskEvery+time.Second)) {
		t.Error("the time between two questions has no end")
	}
}

func TestOnce_AWaitingIssueGoesLastAndIsNotDeferred(t *testing.T) {
	s, state, now, _ := waitingState()
	s.findDue(state, now)
	s.joining = true
	list := []domain.Issue{{ID: "w"}, {ID: "a"}, {ID: "new"}}
	input := s.dispatchInput(list, true)
	if len(input) != 2 || input[0].ID != "new" || input[1].ID != "w" {
		t.Fatalf("the order is %v", input)
	}
	state.BudgetExhausted["w"] = &BudgetExhaustedEntry{Reason: budgetReasonSession}
	state.BudgetExhausted["new"] = &BudgetExhaustedEntry{Reason: budgetReasonSession}
	s.release(state)
	if state.BudgetExhausted["w"] != nil || state.BudgetExhausted["new"] == nil {
		t.Error("max_sessions does not hold exactly the issues that are not asked again")
	}
	state.BudgetExhausted["w"] = &BudgetExhaustedEntry{Reason: budgetReasonMoney}
	if s.release(state); state.BudgetExhausted["w"] == nil {
		t.Error("a question lifts the money budget")
	}
	if s.deferAll(input[1:], deferSlot); len(s.deferred) != 0 {
		t.Error("a question without a slot keeps the run alive")
	}
	if s.findDue(state, now); !s.asks("w") {
		t.Error("a question without a slot is lost")
	}
	s.drop("w") // it got its session
	if s.findDue(state, now); s.asks("w") {
		t.Error("it is asked again at once")
	}
	s.findDue(state, now.Add(time.Hour))
	if got := s.dispatchInput(list[1:], true); slices.ContainsFunc(got, func(i domain.Issue) bool { return i.ID == "w" }) {
		t.Error("an issue that the tracker does not list is asked")
	}
	if s.findDue(state, time.Now()); s.asks("w") {
		t.Error("an issue that the tracker does not list is looked for at every tick")
	}
}

// Projects that take turns take new issues while an issue of the first look works. One that is only asked does not count.
func TestOnce_AQuestionIsNoFirstLook(t *testing.T) {
	s, state, _, only := waitingState()
	delete(state.Running, "a")
	state.Running["w"], state.Running["late"] = &RunningEntry{Identifier: "W"}, &RunningEntry{Identifier: "LATE"}
	state.Claimed["w"], state.Claimed["late"] = struct{}{}, struct{}{}
	if s.firstLeft(state) {
		t.Error("a question keeps the run open for new issues")
	}
	if delete(only, "W"); !s.firstLeft(state) {
		t.Error("the issue works now, and does not count")
	}
}
