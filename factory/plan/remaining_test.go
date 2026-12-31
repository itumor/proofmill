package plan

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestRemainingIsAFieldOfThePlan(t *testing.T) {
	in := ports.PlanIn{Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Author: "x", URL: "u"}}
	answer := func(value string) string {
		return strings.Replace(text("main.go", "go test ./..."), `{"scope"`, `{"remaining":`+value+`,"scope"`, 1)
	}

	// The plan of a model. A blank text gets one more try with the reason.
	for _, bad := range []string{`""`, `"  "`, `null`, `"\u200b"`} {
		f := &fake{answers: []string{answer(bad), answer(`"the second step"`)}}
		p, _, err := fromModel(t, f).Plan(t.Context(), in)
		if err != nil || p.Remaining != "the second step" || len(f.runs) != 2 || !strings.Contains(f.runs[1].Feedback, "remaining") {
			t.Errorf("%s: %+v %v", bad, p, err)
		}
	}
	f := &fake{answers: []string{text("main.go", "go test ./...")}}
	if p, _, err := fromModel(t, f).Plan(t.Context(), in); err != nil || p.Remaining != "" {
		t.Errorf("a plan without the field: %+v %v", p, err)
	}
	if !strings.Contains(f.seen[0], `"remaining"`) {
		t.Error("the planner does not know the field")
	}

	// The plan of a person or of an external program.
	for left, ok := range map[string]bool{"": true, "the second step": true, " \n": false, "\u200b": false} {
		given := good()
		given.Remaining = left
		mine := in
		mine.Given = &given
		_, _, err := planner{}.Plan(t.Context(), mine)
		if err == nil {
			err = contract.ValidatePlan(given) // the router does this next
		}
		if (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "remaining") {
			t.Errorf("%q: %v", left, err)
		}
	}
}
