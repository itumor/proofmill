package credentialtest

import (
	"testing"

	"github.com/itumor/proofmill/internal/agent/agenttest"
)

func TestMain(m *testing.M) {
	agenttest.Main(m, map[string]agenttest.Scenario{})
}
