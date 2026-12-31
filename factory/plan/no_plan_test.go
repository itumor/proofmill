package plan

import (
	"errors"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const gone = "the code that the ticket names is not in the repo"

func TestNoPlanIsPossible(t *testing.T) {
	in := ports.PlanIn{Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Author: "x", URL: "u"}}
	for name, c := range map[string]struct {
		answers []string
		runs    int
	}{
		"at once":               {[]string{`{"no_plan": "` + gone + `"}`}, 1},
		"in a fence":            {[]string{"```json\n{\"no_plan\": \"" + gone + "\"}\n```"}, 1},
		"after a broken answer": {[]string{"", `{"no_plan": "` + gone + `"}`}, 2},
	} {
		f := &fake{answers: c.answers}
		p, used, err := fromModel(t, f).Plan(t.Context(), in)
		none, ok := errors.AsType[*ports.NoPlan](err)
		if !ok || none.Reason != gone || !ports.IsFinal(err) || err.Error() != "refused: no plan is possible: "+gone {
			t.Errorf("%s: %+v %v", name, p, err)
		}
		if len(f.runs) != c.runs || used.InputTokens != int64(10*c.runs) {
			t.Errorf("%s: %d runs, %+v", name, len(f.runs), used)
		}
	}
}

// Whatever does not clearly say that no plan is possible is a broken answer, which is asked again.
func TestNoAnswerIsTriedAgain(t *testing.T) {
	in := ports.PlanIn{Repos: []string{"a/b"}, Ticket: contract.Ticket{Key: "T-1", Title: "t", Author: "x", URL: "u"}}
	for name, bad := range map[string]string{
		"missing or empty":  "",
		"malformed":         `{"no_plan": "` + gone,
		"no reason":         `{"no_plan": ""}`,
		"a blank reason":    `{"no_plan": " \n\u200b"}`,
		"null":              `{"no_plan": null}`,
		"no text":           `{"no_plan": true}`,
		"with a plan":       strings.Replace(text("main.go", "go test ./..."), "{", `{"no_plan":"`+gone+`",`, 1),
		"with an empty one": `{"no_plan": "` + gone + `", "scope": ""}`,
		"twice":             `{"no_plan": "a", "no_plan": "b"}`,
	} {
		f := &fake{answers: []string{bad, text("main.go", "go test ./...")}}
		if p, _, err := fromModel(t, f).Plan(t.Context(), in); err != nil || len(f.runs) != 2 || p.Scope != "s" || !strings.Contains(f.runs[1].Feedback, "cannot be used") {
			t.Errorf("%s, then a plan: %+v %v, %d runs", name, p, err, len(f.runs))
		}
		f = &fake{answers: []string{bad, bad}}
		_, _, err := fromModel(t, f).Plan(t.Context(), in)
		if err == nil || ports.IsFinal(err) || !strings.Contains(err.Error(), "gave no usable answer") || len(f.runs) != 2 {
			t.Errorf("%s, twice: %v, %d runs", name, err, len(f.runs))
		}
		if _, ok := errors.AsType[*ports.NoPlan](err); ok {
			t.Errorf("%s: counts as an answer", name)
		}
	}
}
