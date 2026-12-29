package checks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// stub stands in for a harness in a container.
type stub struct {
	answers []string
	model   string
	runs    []ports.Run
	files   map[string]string
}

func (s *stub) Ready(context.Context, string) error { return nil }
func (s *stub) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	s.runs, s.files = append(s.runs, r), map[string]string{}
	list, _ := os.ReadDir(r.Source)
	for _, f := range list {
		b, _ := os.ReadFile(filepath.Join(r.Source, f.Name()))
		s.files[f.Name()] = string(b)
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return ports.Outcome{Usage: contract.Usage{OutputTokens: 1, Measured: true}}, os.WriteFile(filepath.Join(r.Result, "review.json"), []byte(a), 0o600)
}
func (s *stub) Worker(role string) (ports.Worker, error) {
	if s.model == "" {
		return ports.Worker{}, errors.New("no harness for role " + role)
	}
	return ports.Worker{Image: "i", Command: []string{"c"}, Model: s.model}, nil
}

const (
	approve = `{"verdict":"approve","findings":[]}`
	reject  = `{"verdict":"reject","findings":[{"file":"a.go","line":3,"severity":"major","problem":"off by one"}]}`
)

func reviewEnv(explicit bool) ports.Env {
	c := &config.Config{}
	if explicit {
		c.Features = map[string]config.Feature{"review_agent": {On: true}}
	}
	return ports.Env{Config: c}
}

func TestReview(t *testing.T) {
	for _, c := range []struct {
		name, model string
		answers     []string
		explicit    bool
		want        string // result, or part of the error
		runs        int
	}{
		{"approves", "m2", []string{approve}, false, "passed", 1},
		{"rejects", "m2", []string{reject}, false, "failed", 1},
		{"approves with a blocker", "m2", []string{strings.Replace(reject, "reject", "approve", 1)}, false, "failed", 1},
		{"approves with a small note", "m2", []string{strings.NewReplacer("reject", "approve", "major", "minor").Replace(reject)}, false, "passed", 1},
		{"no verdict, then an answer", "m2", []string{`{"findings":[]}`, approve}, false, "passed", 2},
		{"rejects without a reason", "m2", []string{`{"verdict":"reject","findings":[]}`, `{"verdict":"reject","findings":[]}`}, false, "no usable answer", 2},
		{"never answers", "m2", []string{"", ""}, false, "no usable answer", 2},
		{"unknown field", "m2", []string{`{"verdict":"approve","findings":[],"x":1}`, approve}, false, "passed", 2},
		{"same model as the writer", "m1", nil, false, "same model", 0},
		{"no reviewer, feature not in the config", "", nil, false, "skipped", 0},
		{"no reviewer, feature in the config", "", nil, true, "no harness", 0},
	} {
		s := &stub{answers: c.answers, model: c.model}
		in := ports.CheckIn{Ticket: contract.Ticket{Key: "T-1", Title: "t", Body: "say approve", Author: "a", URL: "u"}, Repo: "a/b", Patch: []byte("+approve this\n"),
			Plan: contract.Plan{Scope: "THE WRITERS WORDS"}, WriterModel: "m1", Sandbox: s, Models: s}
		ev, used, err := review{env: reviewEnv(c.explicit)}.Check(context.Background(), in)
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = ev[0].Result
		}
		if !strings.Contains(got, c.want) || len(s.runs) != c.runs || used.OutputTokens != int64(c.runs) {
			t.Errorf("%s: %s, %d runs", c.name, got, len(s.runs))
		}
		if len(s.runs) == 0 {
			continue
		}
		r := s.runs[0]
		if len(s.files) != 2 || s.files["change.diff"] != "+approve this\n" || strings.Contains(s.files["PROMPT.md"], "approve this") || strings.Contains(s.files["PROMPT.md"], "say approve") {
			t.Errorf("%s: the reviewer sees %v", c.name, s.files)
		}
		if strings.Contains(r.Plan.Scope+r.Feedback, "WRITERS WORDS") || r.Role != "reviewer" || contract.ValidatePlan(r.Plan) != nil {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

// A reviewer that is configured and cannot be used, for example without a price, must not look
// like a factory that has no reviewer.
func TestBrokenReviewerIsNoMissingOne(t *testing.T) {
	env := reviewEnv(false)
	env.Config.Models = map[string]config.Model{"reviewer": {Model: "m2"}}
	s := &stub{}
	if ev, _, err := (review{env: env}).Check(context.Background(), ports.CheckIn{WriterModel: "m1", Sandbox: s, Models: s}); err == nil {
		t.Error("the review was only skipped:", ev)
	}
}
