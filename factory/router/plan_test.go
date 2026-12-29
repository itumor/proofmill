package router

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

type given struct{ p contract.Plan }

func (g given) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	return g.p, contract.Usage{}, nil
}

func TestEveryRepoOfAPlanNeedsACheck(t *testing.T) {
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ first, second, want string }{
		{"", "", ""},
		{"a/app", "a/infra", ""},
		{"a/app", "a/app", "no acceptance check for a/infra"},
		{"", "a/other", "does not change"},
	} {
		p := contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r",
			Changes:          []contract.Change{{Repo: "a/app", Files: []string{"x"}}, {Repo: "a/infra", Files: []string{"y"}}},
			AcceptanceChecks: []contract.Check{{Name: "1", Command: "test -s x", Repo: x.first}, {Name: "2", Command: "test -s y", Repo: x.second}}}
		r := &Router{planner: given{p}, log: log, actor: "test"}
		r.route.To.Repos = []string{"a/app", "a/infra"}
		ctx, done := audit.Watch(context.Background(), log, "test", "T-1", 1, 1)
		state, err := (&job{Router: r}).makePlan(ctx, nil)
		done()
		if x.want == "" && (state != "" || err != nil) || x.want != "" && (state != "refused" || err == nil || !strings.Contains(err.Error(), x.want)) {
			t.Errorf("%q, %q: %s %v", x.first, x.second, state, err)
		}
	}
	p := contract.Plan{AcceptanceChecks: []contract.Check{{Name: "all"}, {Name: "app", Repo: "a/app"}}}
	if a, b := p.ChecksOf("a/app"), p.ChecksOf("a/infra"); len(a) != 2 || len(b) != 1 || b[0].Name != "all" {
		t.Error(a, b)
	}
}

func TestATitleStartsNothing(t *testing.T) {
	got := Inert("Fix it, closes #1 and !2, @team [skip ci] https://forge.example/a/b/issues/3")
	for _, bad := range []string{"#1", "!2", "@team", "[skip ci]", "https://"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q is still active in %q", bad, got)
		}
	}
	if strings.ReplaceAll(got, "\u200b", "") != "Fix it, closes #1 and !2, @team [skip ci] https://forge.example/a/b/issues/3" {
		t.Error("the text changed:", got)
	}
}

func TestClosingWords(t *testing.T) {
	for in, want := range map[string]string{"Closes KAN-1": "Closes \u200bKAN-1", "fixes: GH-7 now": "fixes: \u200bGH-7 now", "KAN-1 is fixed": "KAN-1 is fixed", "Fix the UTF-8 text": "Fix the UTF-8 text"} {
		if got := Inert(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := Visible("a\u202eb\U000e0041\x00\n\u200dc"); got != "ab\nc" {
		t.Errorf("%q", got)
	}
}
