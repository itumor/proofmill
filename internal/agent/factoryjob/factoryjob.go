// Package factoryjob implements [domain.AgentAdapter] under kind "proofmill". One turn is one
// whole factory job: plan, sandbox, checks and request. A job that ends without a request is a
// failed turn, so the orchestrator never hands it over.
package factoryjob

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/itumor/proofmill/internal/agent/agentcore"
	"github.com/itumor/proofmill/internal/agent/usage"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/registry"
)

// Runner does the work. The factory sets Active before it starts the orchestrator.
type Runner interface {
	// Verify checks that the forge accepts the router's credential.
	Verify(ctx context.Context) error
	// Do runs the job of one ticket. An error says why there is no request.
	Do(ctx context.Context, issue domain.Issue) (domain.TokenUsage, error)
}

// Active is the runner of this process. A context from WithRunner has a runner of its own.
var Active Runner

type runnerKey struct{}

// WithRunner returns a context whose sessions use r instead of Active, so that several orchestrators can work
// in one process.
func WithRunner(ctx context.Context, r Runner) context.Context {
	return context.WithValue(ctx, runnerKey{}, r)
}

// runner returns the runner for the sessions of ctx, or nil.
func runner(ctx context.Context) Runner {
	if r, ok := ctx.Value(runnerKey{}).(Runner); ok {
		return r
	}
	return Active
}

const defaultSession = "proofmill"

func init() {
	registry.Agents.RegisterWithMeta("proofmill", New, registry.AgentMeta{
		MCPDialect:            registry.MCPDialectNone,
		MCPDialectNoneReason:  "the worker has no way back to the router",
		UsageLimitRecognition: registry.UsageLimitRecognized,
		UsageSources: usage.Sources{Live: usage.Source{
			Category: usage.SourceOutput,
			Strategy: usage.StrategyLive,
			Spend:    usage.SpendDeclaration{Shape: usage.SpendProcessCumulative, DuringTurn: true},
		}},
		CredentialEnv:       registry.DeclareCredentialEnv(),
		EffortForwarding:    registry.EffortNotForwarded,
		VerificationContext: registry.DeclareVerificationContext(),
	})
}

type adapter struct{}

// New returns the adapter.
func New() (domain.AgentAdapter, error) { return adapter{}, nil }

type session struct {
	verify bool
	usage  domain.TokenUsage
}

func (adapter) StartSession(ctx context.Context, p domain.StartSessionParams) (domain.Session, error) {
	if runner(ctx) == nil {
		return domain.Session{}, &domain.AgentError{Kind: domain.ErrAgentNotFound, Message: "agent kind proofmill only runs through the proofmill command"}
	}
	id, ok := p.Settings["session_id"].(string)
	if !ok {
		id = defaultSession
	}
	probe := agentcore.ResumeProbeFunc[struct{}](func(_ context.Context, resume string) (agentcore.ResumeSignal[struct{}], *domain.AgentError) {
		if resume == id {
			return agentcore.ResumeSignal[struct{}]{Verdict: agentcore.ResumeCarried}, nil
		}
		return agentcore.ResumeSignal[struct{}]{Verdict: agentcore.ResumeReplaced}, nil
	})
	start, startErr := agentcore.ResolveSessionStart(ctx, p.ResumeSessionID, probe, slog.Default())
	if startErr != nil {
		return domain.Session{}, startErr
	}
	return domain.Session{ID: id, CarriedHistory: start.CarriedHistory(), Internal: &session{verify: p.CredentialVerification}}, nil
}

func (adapter) StopSession(context.Context, domain.Session) error { return nil }

func (adapter) RunTurn(ctx context.Context, s domain.Session, p domain.RunTurnParams) (domain.TurnResult, error) {
	st, ok := s.Internal.(*session)
	if !ok {
		return domain.TurnResult{}, errors.New("factoryjob: session of another adapter")
	}
	var spend agentcore.TurnSpend
	var err error
	if st.verify {
		err = runner(ctx).Verify(ctx)
	} else {
		agentcore.EmitSessionStarted(p.OnEvent, "", s.ID)
		var used domain.TokenUsage
		used, err = runner(ctx).Do(ctx, p.Issue)
		st.usage = agentcore.AddUsage(st.usage, used)
		p.OnEvent(domain.AgentEvent{Type: domain.EventTokenUsage, Timestamp: time.Now().UTC(), Usage: st.usage})
		p.OnEvent(domain.AgentEvent{Type: domain.EventToolResult, Timestamp: time.Now().UTC(), ToolName: "factory_job", ToolError: err != nil})
		spend.MarkModelReached()
		spend.MarkSettled()
	}
	ev := agentcore.TurnEvidence{Terminal: agentcore.TerminalSuccess}
	switch {
	case ctx.Err() != nil:
		ev = agentcore.TurnEvidence{Terminal: agentcore.TerminalCancelled, TerminalMessage: ctx.Err().Error()}
	case err != nil:
		ev = agentcore.TurnEvidence{Terminal: agentcore.TerminalFailure, TerminalMessage: err.Error()}
		if !st.verify { // no second try in this run: the ledger of the factory decides about the next one
			ev.TerminalErrorKind = domain.ErrTurnRefused
		}
	}
	r, agentErr := agentcore.FinalizeTurn(p.OnEvent, nil, ev, agentcore.TurnMeta{SessionID: s.ID, UsageMeasured: true}, spend)
	r.Usage = st.usage
	if agentErr != nil {
		return r, agentErr
	}
	return r, nil
}
