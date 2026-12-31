package checks

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// counted is a reviewer whose n-th question, counted from 1, ends as run says.
type counted struct {
	*reviewer
	asked atomic.Int32
	run   func(ctx context.Context, n int32, r ports.Run) (ports.Outcome, error)
}

func (s *counted) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	return s.run(ctx, s.asked.Add(1), r)
}

// measureStub runs the command about 20 cases with s as sandbox and models.
func measureStub(t *testing.T, name string, s *counted) (string, error) {
	t.Helper()
	ports.Register("sandbox", name, func(ports.Env) (ports.Sandbox, error) { return s, nil })
	ports.Register("model_choice", name, func(ports.Env) (ports.Models, error) { return s, nil })
	on := config.Feature{On: true, Settings: map[string]any{"provider": name}}
	c := &config.Config{Routes: []config.Route{{}}, Features: map[string]config.Feature{"sandbox": on, "model_choice": on}}
	dir := cases(t)
	return printed(t, func() error {
		return command.All["review-score"].Run(t.Context(), command.Env{Config: c, Data: t.TempDir(), Actor: "a"}, []string{dir})
	})
}

func TestScoreStopsWithoutAPrice(t *testing.T) {
	unpriced := contract.Usage{InputTokens: 100, OutputTokens: 10}
	for name, run := range map[string]func(context.Context, *reviewer, ports.Run) (ports.Outcome, error){
		"no-price-at-the-end": func(ctx context.Context, r *reviewer, q ports.Run) (ports.Outcome, error) {
			_, err := r.Run(ctx, q)
			return ports.Outcome{Usage: unpriced}, err
		},
		// The proxy reports the call, and the sandbox only notices that its context has ended.
		"no-price-cancelled": func(ctx context.Context, _ *reviewer, q ports.Run) (ports.Outcome, error) {
			if err := audit.Report(ctx, q.Role, "m", unpriced); err == nil {
				t.Error("a call without a price was accepted")
			}
			return ports.Outcome{Usage: unpriced}, ctx.Err()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &counted{reviewer: &reviewer{answer: good}}
			s.run = func(ctx context.Context, _ int32, q ports.Run) (ports.Outcome, error) { return run(ctx, s.reviewer, q) }
			out, err := measureStub(t, name, s)
			if n := s.asked.Load(); n < 1 || n > 4 {
				t.Errorf("%d cases were asked, want 1 to 4", n)
			}
			if out != "" {
				t.Errorf("something was printed:\n%s", out)
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range []string{"m/reviewer", "price", "is missing", "features.model_choice.prices"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("no %q in: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "not good enough") {
				t.Errorf("the wrong cause: %v", err)
			}
		})
	}
}

func TestScoreGoesOnAfterAnotherError(t *testing.T) {
	s := &counted{reviewer: &reviewer{answer: good}}
	s.run = func(ctx context.Context, n int32, q ports.Run) (ports.Outcome, error) {
		switch n {
		case 1:
			return ports.Outcome{}, errors.New("the container did not start")
		case 2: // over usd_per_run, which is another limit than a missing price
			return ports.Outcome{Usage: contract.Usage{InputTokens: 1, USD: 6, Measured: true}}, nil
		}
		return s.reviewer.Run(ctx, q)
	}
	out, err := measureStub(t, "another-error", s)
	if err != nil {
		t.Errorf("two wrong cases are still good enough: %v", err)
	}
	if n := s.asked.Load(); n != 20 {
		t.Errorf("%d cases were asked, want 20", n)
	}
	for _, want := range []string{"(the container did not start)", "(usd_per_run)", "no usable answer: 2 of 20 cases", "\nfound ", "the reviewer is good enough"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}
