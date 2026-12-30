package intake

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

func TestTicketPlanBehaviour(t *testing.T) {
	const checks = "  acceptance_checks:\n    - { name: a, command: go test ./..., regression: true }\n    - { name: b, command: go vet ./... }\n"
	const rest = checks + "  expected_result: ok\n"
	written, err := planInText(planLines + rest + "  behaviour: unchanged\n")
	if err != nil {
		t.Fatal(err)
	}
	p, err := written.plan([]string{"a/b"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Behaviour != "unchanged" || len(p.AcceptanceChecks) != 2 || !p.AcceptanceChecks[0].Regression || p.AcceptanceChecks[1].Regression {
		t.Errorf("the plan lost a field: %+v", p)
	}
	if err := contract.ValidatePlan(*p); err != nil {
		t.Error(err)
	}
	if err := contract.Validate("sandbox", "start.in/properties/plan", *p); err != nil {
		t.Error(err)
	}

	p.Behaviour = "changed"
	if err := contract.ValidatePlan(*p); err == nil || !strings.Contains(err.Error(), "behaviour") {
		t.Error("another value was accepted:", err)
	}

	for _, lost := range []string{"behaviour: unchanged\n", "- regression: true\n"} {
		if _, err := planInText(planLines + rest + lost); err == nil || !strings.Contains(err.Error(), "not indented") {
			t.Errorf("%q outside the plan is lost without a word: %v", lost, err)
		}
	}
}
