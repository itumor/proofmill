package intake

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

func TestTicketPlanProfile(t *testing.T) {
	const rest = "  acceptance_checks: [{ name: a, command: go test ./... }]\n  expected_result: ok\n"
	for text, want := range map[string]string{planLines + rest: "", planLines + rest + "  profile: docs\n": "docs"} {
		written, err := planInText(text)
		if err != nil {
			t.Fatal(err)
		}
		p, err := written.plan([]string{"a/b"})
		if err != nil || p.Profile != want {
			t.Errorf("%q: %+v %v", want, p, err)
		}
		if err := contract.ValidatePlan(*p); err != nil {
			t.Error(err)
		}
	}
	if _, err := planInText(planLines + rest + "profile: docs\n"); err == nil || !strings.Contains(err.Error(), "not indented") {
		t.Error("a profile outside the plan is lost without a word:", err)
	}
}
