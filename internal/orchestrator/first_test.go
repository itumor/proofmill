package orchestrator

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/internal/domain"
)

// An issue that First names goes to the front, and joins a run that has begun while others still wait.
func TestFirstIssuesJoinTheRun(t *testing.T) {
	names := func(all []domain.Issue) string {
		var out []string
		for _, i := range all {
			out = append(out, i.ID)
		}
		return strings.Join(out, " ")
	}
	a, b, late, urgent := domain.Issue{ID: "a"}, domain.Issue{ID: "b"}, domain.Issue{ID: "late"}, domain.Issue{ID: "urgent"}
	begun := func() *onceState {
		s := newOnceState()
		s.setCandidates([]domain.Issue{a, b})
		s.endPoll(false)
		s.deferFor("b", deferSlot)
		return s
	}
	if got := names(begun().dispatchInput(firstOnes([]domain.Issue{a, b, late, urgent}), true)); got != "b" {
		t.Errorf("without First: %q", got)
	}
	First = func(i domain.Issue) bool { return i.ID == "urgent" }
	t.Cleanup(func() { First = nil })
	s := begun()
	if got := names(s.dispatchInput(firstOnes([]domain.Issue{a, b, late, urgent}), true)); got != "urgent b" {
		t.Errorf("with First: %q", got)
	}
	if got := names(s.dispatchInput(firstOnes([]domain.Issue{a, b, late, urgent}), true)); got != "b" {
		t.Errorf("it started twice: %q", got)
	}
}
