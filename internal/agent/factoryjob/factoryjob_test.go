package factoryjob

import (
	"context"
	"errors"
	"testing"

	"github.com/itumor/proofmill/internal/agent/agenttest"
	"github.com/itumor/proofmill/internal/agent/agenttest/credentialtest"
	"github.com/itumor/proofmill/internal/domain"
)

type fake struct{}

type badLogin struct{}

func (fake) Verify(ctx context.Context) error {
	if ctx.Value(badLogin{}) != nil {
		return errors.New("401")
	}
	return nil
}

func (fake) Do(_ context.Context, i domain.Issue) (domain.TokenUsage, error) {
	u := domain.TokenUsage{InputTokens: 100, OutputTokens: 50}
	if i.Identifier == "BAD" {
		return u, errors.New("refused")
	}
	return u, nil
}

// denied is the same adapter in front of a forge that refuses the token.
type denied struct{ domain.AgentAdapter }

func (d denied) RunTurn(ctx context.Context, s domain.Session, p domain.RunTurnParams) (domain.TurnResult, error) {
	return d.AgentAdapter.RunTurn(context.WithValue(ctx, badLogin{}, true), s, p)
}

func TestMain(m *testing.M) {
	Active = fake{}
	m.Run()
}

func turn(t *testing.T, key string) ([]domain.AgentEvent, domain.TurnResult, error) {
	t.Helper()
	a, _ := New()
	s, err := a.StartSession(t.Context(), domain.StartSessionParams{WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var events []domain.AgentEvent
	r, err := a.RunTurn(t.Context(), s, domain.RunTurnParams{Issue: domain.Issue{Identifier: key}, OnEvent: func(e domain.AgentEvent) { events = append(events, e) }})
	return events, r, err
}

func TestJobResultDecidesTheTurn(t *testing.T) {
	if _, r, err := turn(t, "OK"); err != nil || r.ExitReason != domain.EventTurnCompleted {
		t.Errorf("good job: %v, %v", r.ExitReason, err)
	}
	if _, r, err := turn(t, "BAD"); err == nil || r.ExitReason != domain.EventTurnFailed {
		t.Errorf("a refused job ended as %v, %v", r.ExitReason, err)
	}
}

func TestAssertUsageReporting(t *testing.T) {
	events, result, _ := turn(t, "OK")
	agenttest.AssertUsageReporting(t, "proofmill", []agenttest.UsageReportingCase{{Name: "job", Events: events, Result: result}})
}

func TestCredentialVerification(t *testing.T) {
	a, _ := New()
	credentialtest.AssertCredentialVerification(t, "proofmill", []credentialtest.CredentialVerificationCase{
		{Name: "accepted", Adapter: a, Params: domain.StartSessionParams{WorkspacePath: "/tmp/work"}, Want: credentialtest.WantVerified},
		{Name: "refused", Adapter: denied{a}, Params: domain.StartSessionParams{WorkspacePath: "/tmp/work"}, Want: credentialtest.WantUnverified},
	})
}

func TestSessionContinuity(t *testing.T) {
	a, _ := New()
	agenttest.AssertSessionContinuity(t, func(t *testing.T, held, resume string) (domain.Session, error) {
		t.Helper()
		return a.StartSession(t.Context(), domain.StartSessionParams{WorkspacePath: "/tmp/work", ResumeSessionID: resume, Settings: map[string]any{"session_id": held}})
	})
}
