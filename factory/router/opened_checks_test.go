package router

import (
	"context"
	"slices"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// listens keeps what the router tells the gate about each request.
type listens struct {
	yes
	got map[string][]string // the checks, by repo
}

func (l *listens) Opened(_ context.Context, o ports.Opened) (ports.Decision, error) {
	l.got[o.Repo] = append(l.got[o.Repo], o.Checks...)
	return ports.Decision{}, nil
}

// two is a forge with two repos. Each is the bare repo of a plant of its own.
type two struct {
	ports.Forge
	of map[string]*plant
}

func (f two) Remote(repo string) (string, []string, []string) { return f.of[repo].Remote(repo) }
func (f two) Base(ctx context.Context, repo string) (string, error) {
	return f.of[repo].Base(ctx, repo)
}
func (f two) Find(ctx context.Context, repo, a, b string) (ports.Request, error) {
	return f.of[repo].Find(ctx, repo, a, b)
}
func (f two) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	return f.of[in.Repo].Open(ctx, in)
}
func (f two) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	return f.of[repo].State(ctx, repo, id)
}

// The gate has no plan, so the router names the acceptance checks of each repo, and of no other one.
func TestOpenedNamesTheChecksOfThePlan(t *testing.T) {
	gate := &listens{got: map[string][]string{}}
	app, infra := &plant{gates: gate}, &plant{}
	app.start(t)
	infra.start(t)
	r := app.router(t)
	r.route.To.Repos = []string{"a/app", "a/infra"}
	r.forge = two{of: map[string]*plant{"a/app": app, "a/infra": infra}}
	r.planner = given{contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r",
		Changes: []contract.Change{{Repo: "a/app", Files: []string{"x"}}, {Repo: "a/infra", Files: []string{"x"}}},
		AcceptanceChecks: []contract.Check{{Name: "all", Command: "test -s x"}, {Name: "infra", Command: "test -s x", Repo: "a/infra"},
			{Name: "app", Command: "test -s x", Repo: "a/app"}}}}
	r.Do(t.Context(), domain.Issue{Identifier: "1"})
	for repo, want := range map[string][]string{"a/app": {"all", "app"}, "a/infra": {"all", "infra"}} {
		if !slices.Equal(gate.got[repo], want) {
			t.Errorf("%s: the gate got the checks %q, want %q; %+v", repo, gate.got[repo], want, r.Results())
		}
	}
}
