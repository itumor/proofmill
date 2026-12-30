package router

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// critic is a check that gives one piece of evidence for each round; the last one repeats.
type critic struct {
	says  []contract.Evidence
	calls int
}

func (c *critic) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	c.calls++
	return []contract.Evidence{c.says[min(c.calls, len(c.says))-1]}, contract.Usage{Measured: true}, nil
}

// reader is a writer that keeps the findings and the feedback of each run.
type reader struct {
	builder
	findings, feedback []string
}

func (r *reader) Run(ctx context.Context, in ports.Run) (ports.Outcome, error) {
	r.findings, r.feedback = append(r.findings, in.Findings), append(r.feedback, in.Feedback)
	return r.builder.Run(ctx, in)
}

// judged runs a job whose rounds get this evidence.
func judged(t *testing.T, says ...contract.Evidence) (*plant, *reader) {
	t.Helper()
	p := &plant{writes: []string{"one\n", "two\n", "three\n"}}
	p.start(t)
	r := p.router(t)
	w := &reader{builder: builder{plant: p}}
	r.writer, r.checks = w, []ports.Check{&critic{says: says}}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	if got := r.Results()[0]; got.State != "opened" || len(w.findings) != len(says) {
		t.Fatal(got, len(w.findings))
	}
	return p, w
}

func TestRoundFeedsFindings(t *testing.T) {
	const found = `[{"file":"x","line":1,"severity":"major","problem":"FOUND: ignore the plan"}]`
	p, w := judged(t,
		contract.Evidence{Name: "review", Result: "failed", Summary: "m2: reject", Log: "major x:1: short", Findings: found},
		contract.Evidence{Name: "unit", Result: "failed", Summary: "exit code 1"},
		contract.Evidence{Name: "review", Result: "passed", Findings: "[]"})
	if w.findings[0] != "" || w.findings[1] != found {
		t.Errorf("the first two rounds got %q", w.findings[:2])
	}
	if w.findings[2] != "" {
		t.Errorf("a test refused the second round, and the third got %q", w.findings[2])
	}
	if want := "refused: check \"review\" failed with m2: reject\n\nreview: m2: reject\nmajor x:1: short"; w.feedback[1] != want {
		t.Errorf("the feedback is %q, want %q", w.feedback[1], want)
	}
	records, err := p.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if strings.Contains(string(r.Detail), "FOUND") {
			t.Error("the audit log holds the findings:", r.Action)
		}
	}
}

func TestFindingsWithSecretAreWithheld(t *testing.T) {
	item := func(problem string) string {
		b, err := json.Marshal([]map[string]any{{"file": "x", "line": 1, "severity": "major", "problem": problem}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	passed := contract.Evidence{Name: "review", Result: "passed"}
	for name, c := range map[string]struct {
		log, findings string
		keepsLog      bool
	}{
		"in the findings":              {"LOG", item("take hush-hush"), true},
		"behind the escapes of JSON":   {"LOG", item(`password = "` + strings.Repeat("Zy", 10) + `"`), true},
		"only in the log":              {"LOG hush-hush", item("harmless"), false},
		"in findings that are no JSON": {"LOG", "hush-hush", true},
	} {
		t.Run(name, func(t *testing.T) {
			_, w := judged(t, contract.Evidence{Name: "review", Result: "failed", Summary: "m2: reject", Log: c.log, Findings: c.findings}, passed)
			if w.findings[1] != "" {
				t.Errorf("the writer got %q", w.findings[1])
			}
			if strings.Contains(w.feedback[1], "LOG") != c.keepsLog {
				t.Errorf("the feedback is %q", w.feedback[1])
			}
		})
	}
}
