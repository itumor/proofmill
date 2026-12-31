package router

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// planless is a planner that finds no plan, and the tracker that gets the comments.
type planless struct {
	*plant
	reason string
	usd    float64
	calls  int
	said   []string
	fail   error // of the tracker
}

func (p *planless) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	p.calls++
	return contract.Plan{}, contract.Usage{USD: p.usd, Measured: true}, ports.Final(&ports.NoPlan{Reason: p.reason})
}

func (p *planless) Comment(ctx context.Context, t contract.Ticket, text string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if t.Key != "T-1" {
		return errors.New("another ticket")
	}
	p.said = append(p.said, text)
	return p.fail
}

func (p *planless) do(t *testing.T, in ports.Intake) Result {
	t.Helper()
	if p.log == nil {
		p.start(t)
	}
	r := p.router(t)
	r.planner, r.Intake = p, in
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	return r.Results()[0]
}

const (
	gone   = "the code that the ticket names is not in the repo"
	noPlan = "refused: no plan is possible: "
)

func TestNoPlanEndsTheJobAtOnce(t *testing.T) {
	p := &planless{plant: &plant{}, reason: gone}
	for _, before := range []string{"", "not tried again, because neither the ticket nor the config changed: "} { // the second run says nothing new
		if r := p.do(t, p); r.State != "refused" || r.Reason != before+noPlan+gone {
			t.Fatalf("%s: %s", r.State, r.Reason)
		}
	}
	if p.calls != 1 || len(p.fed) != 0 || len(p.tries(t)) != 0 || p.count(t, "replan") != 0 || p.count(t, "job.refused") != 1 {
		t.Errorf("%d plans, %d runs of the writer, tries %+v", p.calls, len(p.fed), p.tries(t))
	}
	if len(p.said) != 1 || p.said[0] != "Proofmill: "+noPlan+gone || p.count(t, "comment.failed") != 0 {
		t.Errorf("comments %q", p.said)
	}

	// The tracker says no, or cannot comment at all.
	p = &planless{plant: &plant{}, reason: gone, fail: errors.New("403 Forbidden for hush-hush")}
	if r := p.do(t, p); r.State != "refused" || r.Reason != noPlan+gone || len(p.said) != 1 || p.count(t, "comment.failed") != 1 || strings.Contains(p.everything(t), "hush-hush") {
		t.Errorf("a comment that is refused: %s: %s, %q", r.State, r.Reason, p.said)
	}
	p = &planless{plant: &plant{}, reason: gone}
	if r := p.do(t, p.plant); r.State != "refused" || r.Reason != noPlan+gone || len(p.said) != 0 || p.count(t, "comment.failed") != 0 {
		t.Errorf("an intake without comments: %s: %s", r.State, r.Reason)
	}

	// The answer reached the limit of the run. It stays an answer, and people still read it on the ticket.
	p = &planless{plant: &plant{cfg: &config.Config{Limits: map[string]float64{"usd_per_run": 1}}}, reason: gone, usd: 2}
	if r := p.do(t, p); r.State != "refused" || !strings.Contains(r.Reason, "(usd_per_run)") || !strings.HasSuffix(r.Reason, "; "+noPlan+gone) || len(p.said) != 1 {
		t.Errorf("at the limit: %s: %s, %q", r.State, r.Reason, p.said)
	}

	// The request of a bot has no ticket.
	p = &planless{plant: &plant{}, reason: gone}
	p.start(t)
	r := p.router(t)
	r.planner, r.Intake = p, p
	j := r.job("T-1")
	j.ticket, j.update = contract.Ticket{Key: "T-1"}, &update{}
	if state, err := j.makePlan(t.Context(), nil); state != "refused" || err == nil || j.comment != "" {
		t.Errorf("a bot: %s %v, %q", state, err, j.comment)
	}
}

func TestNoPlanReasonIsCheckedForSecrets(t *testing.T) {
	for name, c := range map[string]struct{ reason, value string }{
		"by its form":        {"the ticket has " + fakePair, fakeValue},
		"a key":              {"see " + fakeKey, fakeValue},
		"our own":            {"use hush-hush for it", "hush-hush"},
		"hidden characters":  {"see " + fakeKey[:9] + "\u200b" + fakeKey[9:], fakeKey[9:]},
		"behind a long text": {strings.Repeat("word ", 98) + fakeKey, "AKIA"},
	} {
		t.Run(name, func(t *testing.T) {
			p := &planless{plant: &plant{}, reason: c.reason}
			r := p.do(t, p)
			if r.State != "refused" || !strings.HasPrefix(r.Reason, noPlan+"[text withheld: it contains a ") {
				t.Errorf("%s: %s", r.State, r.Reason)
			}
			if len(p.said) != 1 || strings.ReplaceAll(p.said[0], "\u200b", "") != "Proofmill: "+r.Reason {
				t.Errorf("comments %q", p.said)
			}
			if all := r.Reason + strings.Join(p.said, "") + p.everything(t); strings.Contains(all, c.value) {
				t.Error("the value is shown")
			}
		})
	}

	// Without a secret it is one short line, in which nothing works.
	p := &planless{plant: &plant{}, reason: "Closes #1,\n\n@team [skip ci] https://x.example/3 " + strings.Repeat("ä", 900)}
	r := p.do(t, p)
	if r.State != "refused" || len(p.said) != 1 || strings.Contains(p.said[0], "\n") || len(p.said[0]) > 700 || strings.ReplaceAll(p.said[0], "\u200b", "") != "Proofmill: "+r.Reason {
		t.Fatalf("%s: %s, %q", r.State, r.Reason, p.said)
	}
	for _, bad := range []string{"#1", "@team", "[skip ci]", "https://"} {
		if strings.Contains(p.said[0], bad) {
			t.Errorf("%q is still active in %q", bad, p.said[0])
		}
	}
}

func TestNoAnswerIsTriedAgain(t *testing.T) {
	broken := errors.New("the planner gave no usable answer: the file is missing or empty")
	p := &plant{plan: step{n: 2, err: broken}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "opened" || p.plan.calls != 3 || len(p.tries(t)) != 2 {
		t.Errorf("%s: %s, %d plans", r.State, r.Reason, p.plan.calls)
	}

	p = &plant{plan: step{n: 1000, err: broken}}
	p.start(t)
	if r := p.run(t.Context(), t); r.State != "failed" || p.plan.calls != 4 || !strings.Contains(r.Reason, "no try is left") {
		t.Errorf("%s: %s, %d plans", r.State, r.Reason, p.plan.calls)
	}
}
