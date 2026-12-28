package intake

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/e2e/connect/stub"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
	_ "github.com/sortie-ai/sortie/internal/scm/github"
	_ "github.com/sortie-ai/sortie/internal/tracker/jira"
)

// Jira Cloud returns the newest hundred changes and calls their number the total. Whoever rewrote
// the text before them must not vanish.
func TestAFullPageOfJiraChangesHidesOlderOnes(t *testing.T) {
	page := func(n int) string {
		return fmt.Sprintf(`{"changelog":{"startAt":0,"maxResults":100,"total":%d,"histories":[%s]}}`, n,
			strings.TrimSuffix(strings.Repeat(`{"author":{"accountId":"bot"},"items":[{"field":"status"}]},`, n), ","))
	}
	for name, c := range map[string]struct {
		answer string
		want   []string
	}{
		"full page":      {page(100), []string{somebody}},
		"control: short": {page(99), []string{}},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(c.answer)) }))
		tr := &tracker{conn: config.Connection{Type: "jira", Flavor: "cloud"}, endpoint: s.URL, project: "KAN", token: "a:b"}
		if got, err := tr.editors(t.Context(), domain.Issue{Identifier: "KAN-7"}, "ann"); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %v", name, got, err)
		}
		s.Close()
	}
}

func TestFetchWaitsForARateLimitWith403(t *testing.T) {
	for name, c := range map[string]struct {
		header, value, body string
		want                int
	}{
		"secondary":         {"Retry-After", "0", "secondary rate limit", 2},
		"primary":           {"X-RateLimit-Remaining", "0", "", 2},
		"control: no right": {"X-RateLimit-Remaining", "4999", "Resource not accessible", 1},
	} {
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls++; calls == 1 {
				w.Header().Set(c.header, c.value)
				w.Header().Set("X-RateLimit-Reset", "1")
				w.WriteHeader(403)
				w.Write([]byte(c.body))
			}
		}))
		if _, err := fetch(t.Context(), "GET", s.URL, "x", nil); calls != c.want || (err == nil) != (c.want == 2) {
			t.Errorf("%s: %d calls, %v", name, calls, err)
		}
		s.Close()
	}
}

func TestLinearSaysWhy(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":null,"errors":[{"message":"Entity not found: Issue"}]}`))
	}))
	defer s.Close()
	tr := &tracker{conn: config.Connection{Type: "linear"}, endpoint: s.URL, project: "ENG", token: "x"}
	if _, err := tr.author(t.Context(), domain.Issue{ID: "1", Identifier: "ENG-1"}); err == nil || !strings.Contains(err.Error(), "Entity not found") {
		t.Error(err)
	}
}

// A command that names a job has the key only. GitHub calls the ticket 7 and the job acme-app-7, and
// text and title have to come back too.
func TestATicketIsFoundAgainByTheNameOfItsJob(t *testing.T) {
	g := stub.NewGitHub(t)
	g.Commit("acme/app", "main", map[string]string{"a": "1"})
	g.Issues["acme/app"] = []stub.Issue{{Number: 7, Title: "wrong", Body: "a text", Author: "ann", Labels: []string{"factory"}, State: "open"}}
	j := stub.NewJira(t, false)
	j.Items = []*stub.Item{{Key: "KAN-7", Title: "wrong", Body: "a text", Author: "ann", Status: "Done"}}
	for key, c := range map[string]struct{ conn config.Connection }{
		"acme-app-7": {config.Connection{Type: "github", URL: g.URL, Path: "acme/app"}},
		"KAN-7":      {config.Connection{Type: "jira", Flavor: "data-center", URL: j.URL, Path: "KAN"}},
	} {
		t.Setenv("PROOFMILL_TEST_TOKEN", map[string]string{"github": g.Token, "jira": j.Token}[c.conn.Type])
		c.conn.Token = "env:PROOFMILL_TEST_" + "TOKEN"
		e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": c.conn}}}
		e.Route.From.Connection, e.Route.To.Repos = "c", []string{"acme/app"}
		in, err := newIntake(e)
		if err != nil {
			t.Fatal(err)
		}
		got, err := in.(*tracker).ByKey(t.Context(), key)
		if err != nil || got.Key != key || got.Title != "wrong" || strings.TrimSpace(got.Body) != "a text" || got.Author != "ann" {
			t.Errorf("%s: %+v %v", key, got, err)
		}
		for _, other := range []string{"7", "acme-web-7", "KAN-8", "acme-app-8"} { // control
			if got, err := in.(*tracker).ByKey(t.Context(), other); err == nil {
				t.Errorf("%s found %+v", other, got)
			}
		}
	}
}
