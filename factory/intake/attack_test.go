package intake

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

func TestPlanInTheTextOfATicketFile(t *testing.T) {
	dir := t.TempDir()
	body := strconv.Quote("Please.\n\n" + planLines)
	os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("{key: A, title: a, author: ann, body: "+body+"}"), 0o600)
	os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"key": "B", "title": "b", "author": "ann", "body": `+body+`}`), 0o600)
	os.WriteFile(filepath.Join(dir, "c.yaml"), []byte("{key: C, title: c, author: ann, plan: {files: [f]}, body: "+body+"}"), 0o600)
	os.WriteFile(filepath.Join(dir, "d.yaml"), []byte("{key: D, title: d, author: ann, body: \"proofmill-plan: x\"}"), 0o600)
	os.WriteFile(filepath.Join(dir, "e.yaml"), []byte("{key: E, title: e, author: ann, body: no plan}"), 0o600)
	e, _ := fileRoute(dir)
	p, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"A", "B"} {
		if _, plan, err := p.Ticket(t.Context(), domain.Issue{Identifier: key}); err != nil || plan == nil || plan.Scope != "s" || plan.Changes[0].Repo != "o/first" {
			t.Error(key, plan, err)
		}
	}
	for _, key := range []string{"C", "D"} { // two plans, and one that cannot be read
		if _, plan, err := p.Ticket(t.Context(), domain.Issue{Identifier: key}); err == nil {
			t.Error(key, "was accepted:", plan)
		}
	}
	if _, plan, err := p.Ticket(t.Context(), domain.Issue{Identifier: "E"}); err != nil || plan != nil {
		t.Error("E", plan, err)
	}
}

// With another name for "todo" a ticket still needs every label of the route.
func TestAnotherTodoKeepsTheLabelsOfTheRoute(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	for _, typ := range []string{"github", "gitlab", "gitea"} {
		for todo, want := range map[string][]string{"": {"team"}, "factory": {"team"}, "Bereit": {"factory", "team"}} {
			c := config.Connection{Type: typ, URL: "https://x", Path: "o/r", Token: "env:PROOFMILL_TEST_TOKEN"}
			if todo != "" {
				c.Statuses = map[string]string{"todo": todo}
			}
			e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": c}}}
			e.Route.From.Connection, e.Route.From.Labels, e.Route.To.Repos = "c", []string{"factory", "team"}, []string{"o/r"}
			p, err := newIntake(e)
			if err != nil {
				t.Fatal(err)
			}
			if got := p.(*tracker).labels; !slices.Equal(got, want) {
				t.Errorf("%s with todo %q asks for %v, want %v", typ, todo, got, want)
			}
		}
	}
}
