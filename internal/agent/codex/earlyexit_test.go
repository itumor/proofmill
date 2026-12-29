package codex

import (
	"testing"

	"github.com/itumor/proofmill/internal/agent/agenttest/credentialtest"
	"github.com/itumor/proofmill/internal/domain"
)

func TestEarlyExitConformance(t *testing.T) {
	// Not parallel: AssertEarlyExitReport sets PATH through t.Setenv.
	adapter, err := NewCodexAdapter()
	if err != nil {
		t.Fatalf("NewCodexAdapter() error = %v", err)
	}

	credentialtest.AssertEarlyExitReport(t, "codex", adapter, domain.AgentConfig{})
}
