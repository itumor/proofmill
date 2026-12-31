package orchestrator

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/itumor/proofmill/internal/domain"
)

// OnceResult reports how a [Orchestrator.Run] started with
// [OrchestratorParams.Once] ended. The zero value means the run settled with
// nothing to report.
type OnceResult struct {
	// Interrupted reports that Run returned through context cancellation.
	Interrupted bool

	// PollFailed reports that the single poll's preflight failed or its
	// candidate fetch errored while the context was live.
	PollFailed bool

	// Issues counts the issues with at least one recorded outcome.
	Issues int

	// NotSucceeded lists, sorted, the identifiers (issue IDs when the
	// identifier is empty) of issues whose latest outcome is not
	// [RunOutcomeSucceeded].
	NotSucceeded []string

	// NotRun counts the single poll's candidates with no recorded outcome.
	NotRun int

	// Outcomes lists, sorted by identifier, the latest outcome of every
	// issue with a recorded outcome. It is nil when none was recorded.
	Outcomes []OnceOutcome
}

// OnceOutcome is the latest outcome once mode recorded for one issue.
type OnceOutcome struct {
	// Identifier is the issue identifier, or the issue ID when the
	// identifier is empty.
	Identifier string

	// Outcome is the latest recorded outcome.
	Outcome RunOutcome
}

// deferKind says what a deferred single-poll candidate waits for.
type deferKind int

const (
	// deferSlot waits for capacity that a finishing session frees.
	deferSlot deferKind = iota + 1
	// deferTick waits for the next tick to evaluate it again.
	deferTick
	// deferGone was not in the last fetch although a slot was free. The next
	// one decides.
	deferGone
)

// onceState is the bookkeeping of a once-mode run. The event-loop goroutine
// owns it; [Orchestrator.OnceResult] reads it only after Run returns. An
// orchestrator outside once mode holds a nil *onceState, and the methods the
// tick and the exit handlers call unguarded do nothing on that receiver.
type onceState struct {
	polled      bool
	pollFailed  bool
	interrupted bool
	candidates  map[string]struct{}
	deferred    map[string]deferKind
	outcomes    map[string]OnceOutcome

	first   map[string]struct{} // the candidates of the single poll, without those that joined later
	joining bool                // whether this tick takes issues that the run has not seen

	waiting map[string]time.Time // the issues that wait for another one, with the time of their last question
	asking  map[string]struct{}  // those of them that this tick may ask again

	hooks *Hooks // of the context of this run; nil: the variables of the package count
}

// Again, when set, lets once mode poll again while an issue still waits or works and a slot is free. It is
// asked on each such tick, on the event loop. When it says yes, issues that this run has not seen join it.
// first tells whether an issue of the single poll still waits or works. It is set before Run.
var Again func(first bool) bool

// Sign, when set, is called on each tick of once mode that passed the preflight, on the event loop, also while
// no slot is free. So it shows that the loop which starts the sessions still turns. It is set before Run.
var Sign func()

// First, when set, tells the issues that go before all others. In once mode such an issue also joins the
// run when it appears after the poll, as long as other candidates still wait. It is set before Run.
var First func(domain.Issue) bool

// Waits, when set, tells of an issue whether its last session only found that it has to wait for another issue, and no
// later one got past that. Once mode offers such an issue again while a session works of which this is not true. In
// between, the issue has no session and does not keep the run alive. It is set before Run.
var Waits func(identifier string) bool

// Ask, when set, says whether issues may be offered again now. It is asked only when one is due, and set before Run.
var Ask func() bool

// AskEvery is the shortest time between the end of a session that found a wait and the next offer of its issue. With
// more than five such issues it grows with their number, up to five times as long, because each question costs calls
// to a tracker and a forge. It is set before Run.
var AskEvery = time.Minute

// Hooks are First, Again, Sign, Waits and Ask for one orchestrator, so that several can work in one process. Each may
// be nil.
type Hooks struct {
	First func(domain.Issue) bool
	Again func(first bool) bool
	Sign  func()
	Waits func(identifier string) bool
	Ask   func() bool

	// Polled is called on the event loop at the end of each tick that fetched the candidates. running is how
	// many sessions this orchestrator has then, with those that an earlier tick began. waiting are the
	// identifiers of the issues that only a missing slot holds back, in the order in which they go on.
	Polled func(running int, waiting []string)

	// Full asks Again also while no slot is free, so that Polled can tell of an issue that came in the meantime.
	Full bool
}

type hooksKey struct{}

// WithHooks returns a context whose [Orchestrator.Run] uses h instead of the variables of this package.
func WithHooks(ctx context.Context, h Hooks) context.Context {
	return context.WithValue(ctx, hooksKey{}, h)
}

// takeHooks keeps the hooks of ctx for this run, when it has some.
func (s *onceState) takeHooks(ctx context.Context) {
	if h, ok := ctx.Value(hooksKey{}).(Hooks); ok && s != nil {
		s.hooks = &h
	}
}

// hook returns the hooks of this run.
func (s *onceState) hook() Hooks {
	if s != nil && s.hooks != nil {
		return *s.hooks
	}
	return Hooks{First: First, Again: Again, Sign: Sign, Waits: Waits, Ask: Ask}
}

// firstOnes moves the issues that First names to the front.
func firstOnes(sorted []domain.Issue) []domain.Issue { return toFront(sorted, First) }

// firstOnes moves the issues that the hook First of this run names to the front.
func (s *onceState) firstOnes(sorted []domain.Issue) []domain.Issue {
	if s == nil || s.hooks == nil {
		return firstOnes(sorted)
	}
	return toFront(sorted, s.hooks.First)
}

func toFront(sorted []domain.Issue, first func(domain.Issue) bool) []domain.Issue {
	if first != nil {
		slices.SortStableFunc(sorted, func(a, b domain.Issue) int {
			rank := map[bool]int{true: 0, false: 1}
			return rank[first(a)] - rank[first(b)]
		})
	}
	return sorted
}

// ticked tells the hook Polled that a tick is over which fetched the candidates. held are the holds of its pass
// over input.
func (s *onceState) ticked(running int, input []domain.Issue, held map[string]*HeldEntry) {
	if s == nil {
		return
	}
	polled := s.hook().Polled
	if polled == nil {
		return
	}
	var waiting []string
	for _, issue := range input {
		if h := held[issue.ID]; h != nil && h.Reason == SkipAgentSlotsFull && !s.asks(issue.ID) {
			waiting = append(waiting, cmp.Or(issue.Identifier, issue.ID))
		}
	}
	polled(running, waiting)
}

func newOnceState() *onceState {
	return &onceState{
		candidates: make(map[string]struct{}),
		deferred:   make(map[string]deferKind),
		outcomes:   make(map[string]OnceOutcome),
		first:      make(map[string]struct{}),
		waiting:    make(map[string]time.Time),
		asking:     make(map[string]struct{}),
	}
}

// ended notes at the end of a session whether its issue has to be asked again.
func (s *onceState) ended(issueID, identifier string) {
	if s == nil {
		return
	}
	if s.onlyWaits(identifier) {
		s.waiting[issueID] = time.Now()
	} else {
		delete(s.waiting, issueID)
	}
}

func (s *onceState) onlyWaits(identifier string) bool {
	waits := s.hook().Waits
	return waits != nil && waits(identifier)
}

// asks reports whether this tick offers the issue again because it waited for another one.
func (s *onceState) asks(issueID string) bool {
	if s == nil {
		return false
	}
	_, ok := s.asking[issueID]
	return ok
}

// findDue chooses the issues that this tick may ask again. Only a session that works on something allows that, so
// issues that wait keep neither the run nor each other alive.
func (s *onceState) findDue(state *State, now time.Time) {
	clear(s.asking)
	if !s.polled || len(s.waiting) == 0 || GlobalAvailableSlots(state.MaxConcurrentAgents, len(state.Running)) == 0 {
		return
	}
	works := false
	for _, entry := range state.Running {
		works = works || !s.onlyWaits(entry.Identifier)
	}
	if !works {
		return
	}
	every := min(max(AskEvery, AskEvery*time.Duration(len(s.waiting))/5), 5*AskEvery)
	for issueID, last := range s.waiting {
		_, claimed := state.Claimed[issueID]
		if !claimed && state.Running[issueID] == nil && state.RetryAttempts[issueID] == nil && now.Sub(last) >= every {
			s.asking[issueID] = struct{}{}
		}
	}
	if ask := s.hook().Ask; len(s.asking) > 0 && ask != nil && !ask() {
		clear(s.asking)
	}
}

// release lifts the session budget from the issues that this tick asks again: a session that only found a wait was
// no try. Every other budget still holds them.
func (s *onceState) release(state *State) {
	if s == nil {
		return
	}
	for issueID := range s.asking {
		if entry := state.BudgetExhausted[issueID]; entry != nil && entry.Reason == budgetReasonSession {
			delete(state.BudgetExhausted, issueID)
		}
	}
}

func (s *onceState) record(issueID, identifier string, outcome RunOutcome) {
	if s == nil {
		return
	}
	s.outcomes[issueID] = OnceOutcome{Identifier: identifier, Outcome: outcome}
}

func (s *onceState) hasOutcome(issueID string) bool {
	_, ok := s.outcomes[issueID]
	return ok
}

// pollNeeded reports whether a tick has candidates to fetch: the single poll
// has not run, a candidate of it still waits, or an issue is due to be asked
// again.
func (s *onceState) pollNeeded() bool {
	return s == nil || !s.polled || len(s.deferred) > 0 || len(s.asking) > 0
}

// lookAgain decides whether this tick polls for issues that the run has not
// seen. Without [Again] it never does. It also finds the issues that this tick
// asks again.
func (s *onceState) lookAgain(state *State) bool {
	if s == nil {
		return false
	}
	hook := s.hook()
	if hook.Sign != nil {
		hook.Sign()
	}
	s.findDue(state, time.Now())
	s.joining = hook.Again != nil && s.polled && !s.settled(state) &&
		(hook.Full || GlobalAvailableSlots(state.MaxConcurrentAgents, len(state.Running)) > 0) &&
		hook.Again(s.firstLeft(state))
	return s.joining
}

// firstLeft reports whether a candidate of the single poll is still deferred,
// running, claimed, or waiting for a retry. One that is only asked again does
// not count, or it could keep the run open for new issues for ever.
func (s *onceState) firstLeft(state *State) bool {
	for issueID := range s.first {
		if entry := state.Running[issueID]; entry != nil && s.onlyWaits(entry.Identifier) {
			continue
		}
		_, deferred := s.deferred[issueID]
		_, claimed := state.Claimed[issueID]
		if deferred || claimed || state.Running[issueID] != nil || state.RetryAttempts[issueID] != nil {
			return true
		}
	}
	return false
}

// endPoll marks the single poll as run, failed or not. Only the first call
// counts.
func (s *onceState) endPoll(failed bool) {
	if s == nil || s.polled {
		return
	}
	s.polled = true
	s.pollFailed = failed
}

// setCandidates remembers the candidates of the single poll. It ignores
// every later fetch.
func (s *onceState) setCandidates(issues []domain.Issue) {
	if s == nil || s.polled {
		return
	}
	for _, issue := range issues {
		s.candidates[issue.ID] = struct{}{}
		s.first[issue.ID] = struct{}{}
	}
}

// deferFor lets a candidate wait for a later tick. An issue that is only asked
// again stays due instead, because a deferred one keeps the run alive.
func (s *onceState) deferFor(issueID string, kind deferKind) {
	if s == nil || s.asks(issueID) {
		return
	}
	s.deferred[issueID] = kind
}

func (s *onceState) deferAll(issues []domain.Issue, kind deferKind) {
	for _, issue := range issues {
		s.deferFor(issue.ID, kind)
	}
}

// drop forgets a candidate that no later tick of this process dispatches,
// whether it was dispatched or declined.
func (s *onceState) drop(issueID string) {
	if s == nil {
		return
	}
	delete(s.deferred, issueID)
	if s.asks(issueID) {
		s.waiting[issueID] = time.Now()
	}
}

// declined updates the bookkeeping for a candidate the evaluation did not
// dispatch. A blocker read that failed or was not made waits for a later
// tick; a spend window or usage-limit hold ends the issue's part of the run
// as stopped; every other reason is final.
func (s *onceState) declined(issue domain.Issue, reason SkipReason) {
	switch {
	case reason == SkipBlockersNotRead || reason == SkipBlockersUnresolved:
		s.deferFor(issue.ID, deferTick)
	case isSpendCeilingReason(reason) || reason == SkipUsageLimit:
		s.drop(issue.ID)
		s.record(issue.ID, issue.Identifier, RunOutcomeStopped)
	default:
		s.drop(issue.ID)
	}
}

// dispatchFailed ends an issue's part of the run as failed, for a candidate
// whose agent kind, template, or attempt settings could not be resolved.
func (s *onceState) dispatchFailed(issue domain.Issue) {
	s.drop(issue.ID)
	s.record(issue.ID, issue.Identifier, RunOutcomeFailed)
}

// dropSlotWaiters forgets every candidate waiting for capacity. It runs when
// no session is left to free any.
func (s *onceState) dropSlotWaiters() {
	if s == nil {
		return
	}
	for issueID, kind := range s.deferred {
		if kind == deferSlot {
			delete(s.deferred, issueID)
		}
	}
}

// dispatchInput returns the candidates a tick may dispatch: all of them on the
// single poll, and afterwards only the deferred ones, those that join, and
// behind them those that are asked again. A
// deferred ID that the fetch does not return keeps waiting while no slot is
// free, because one fetch can miss an issue. With a free slot it gets one more
// fetch, and is dropped when that one does not return it either.
func (s *onceState) dispatchInput(sorted []domain.Issue, free bool) []domain.Issue {
	if s == nil || !s.polled {
		return sorted
	}
	first := s.hook().First
	input := make([]domain.Issue, 0, len(s.deferred)+len(s.asking))
	var again []domain.Issue
	returned := make(map[string]struct{}, len(sorted))
	for _, issue := range sorted {
		returned[issue.ID] = struct{}{}
		_, waits := s.deferred[issue.ID]
		if _, seen := s.candidates[issue.ID]; !seen && (s.joining || first != nil && first(issue)) {
			s.candidates[issue.ID] = struct{}{}
			waits = true
		}
		if waits {
			input = append(input, issue)
		} else if s.asks(issue.ID) {
			again = append(again, issue)
		}
	}
	for issueID := range s.asking {
		if _, ok := returned[issueID]; !ok { // closed, or taken out of the queue, so the next look can wait too
			s.waiting[issueID] = time.Now()
		}
	}
	for issueID, kind := range s.deferred {
		if _, ok := returned[issueID]; ok || !free {
			continue
		}
		if kind == deferGone {
			delete(s.deferred, issueID)
		} else {
			s.deferred[issueID] = deferGone
		}
	}
	return append(input, again...)
}

// settled reports whether the single poll ran and no issue is left running,
// claimed, waiting for a retry, or deferred.
func (s *onceState) settled(state *State) bool {
	return s.polled && len(s.deferred) == 0 &&
		len(state.Running) == 0 && len(state.Claimed) == 0 && len(state.RetryAttempts) == 0
}

func (s *onceState) result() OnceResult {
	result := OnceResult{
		Interrupted: s.interrupted,
		PollFailed:  s.pollFailed,
		Issues:      len(s.outcomes),
	}
	for issueID, recorded := range s.outcomes {
		identifier := cmp.Or(recorded.Identifier, issueID)
		result.Outcomes = append(result.Outcomes, OnceOutcome{Identifier: identifier, Outcome: recorded.Outcome})
		if recorded.Outcome != RunOutcomeSucceeded {
			result.NotSucceeded = append(result.NotSucceeded, identifier)
		}
	}
	slices.Sort(result.NotSucceeded)
	slices.SortFunc(result.Outcomes, func(a, b OnceOutcome) int { return cmp.Compare(a.Identifier, b.Identifier) })
	for issueID := range s.candidates {
		if !s.hasOutcome(issueID) {
			result.NotRun++
		}
	}
	return result
}

// OnceResult reports how a run started with [OrchestratorParams.Once] ended.
// It returns the zero value for an orchestrator built without Once, and its
// result is meaningful only after [Orchestrator.Run] returns.
func (o *Orchestrator) OnceResult() OnceResult {
	if o.once == nil {
		return OnceResult{}
	}
	return o.once.result()
}
