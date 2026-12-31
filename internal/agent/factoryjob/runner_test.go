package factoryjob

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itumor/proofmill/internal/domain"
)

// named is a runner that says who it is.
type named string

func (n named) Verify(context.Context) error { return errors.New("verified by " + string(n)) }

func (n named) Do(context.Context, domain.Issue) (domain.TokenUsage, error) {
	return domain.TokenUsage{}, errors.New("done by " + string(n))
}

// Each session uses the runner of its context, also when others work in the same process. Without one it is Active.
func TestRunnerOfTheContext(t *testing.T) {
	a, _ := New()
	for _, x := range []struct {
		ctx    context.Context
		verify bool
		want   string
	}{
		{WithRunner(t.Context(), named("one")), false, "done by one"},
		{WithRunner(t.Context(), named("two")), false, "done by two"},
		{WithRunner(t.Context(), named("two")), true, "verified by two"},
		{t.Context(), false, "refused"}, // the fake of this package
	} {
		s, err := a.StartSession(x.ctx, domain.StartSessionParams{WorkspacePath: t.TempDir(), CredentialVerification: x.verify})
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.RunTurn(x.ctx, s, domain.RunTurnParams{Issue: domain.Issue{Identifier: "BAD"}, OnEvent: func(domain.AgentEvent) {}})
		if err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%v, want %q", err, x.want)
		}
	}

	old := Active
	Active = nil
	defer func() { Active = old }()
	if _, err := a.StartSession(t.Context(), domain.StartSessionParams{}); err == nil {
		t.Error("a session begins without a runner")
	}
	if _, err := a.StartSession(WithRunner(t.Context(), named("one")), domain.StartSessionParams{WorkspacePath: t.TempDir()}); err != nil {
		t.Error("the runner of the context does not count without Active:", err)
	}
}
