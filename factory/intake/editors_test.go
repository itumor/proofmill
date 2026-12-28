package intake

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/internal/domain"
)

// The answers follow the public API documentation of each tracker.
func TestEditors(t *testing.T) {
	jira := func(total string) string {
		return `{"changelog":{"startAt":0,"total":` + total + `,"histories":[{"author":{"name":"ann"},"items":[{"field":"description"}]},
			{"author":{"name":"bot"},"items":[{"field":"status"}]},{"author":{"name":"mallory"},"items":[{"field":"labels"},{"field":"summary"}]}]}}`
	}
	graph := func(edits, titles string) string {
		return `{"data":{"repository":{"issue":{"userContentEdits":` + edits + `,"timelineItems":` + titles + `}}}}`
	}
	none := `{"totalCount":0,"nodes":[]}`
	for name, c := range map[string]struct {
		kind, answer string
		want         []string // nil: an error
	}{
		"jira":               {"jira", jira("3"), []string{"mallory"}},
		"jira, long history": {"jira", jira("300"), []string{somebody}},
		"jira, no history":   {"jira", `{}`, []string{somebody}},
		"gitlab":             {"gitlab", `[{"system":true,"body":"changed the description","author":{"username":"mallory"}},{"system":false,"body":"changed the description","author":{"username":"bob"}},{"system":true,"body":"added label","author":{"username":"bot"}},{"system":true,"body":"changed title from **a** to **b**","author":{"username":"ann"}}]`, []string{"mallory"}},
		"gitlab, full page":  {"gitlab", "[" + strings.TrimSuffix(strings.Repeat(`{"body":"x"},`, 100), ",") + "]", []string{somebody}},
		"github":             {"github", graph(`{"totalCount":2,"nodes":[{"editor":{"login":"ann"}},{"editor":{"login":"mallory"}}]}`, `{"totalCount":1,"nodes":[{"actor":{"login":"eve"}}]}`), []string{"mallory", "eve"}},
		"github, gone":       {"github", graph(`{"totalCount":1,"nodes":[{"editor":null}]}`, none), []string{somebody}},
		"github, long":       {"github", graph(`{"totalCount":101,"nodes":[]}`, none), []string{somebody}},
		"github, untouched":  {"github", graph(none, none), []string{}},
		"github, no right":   {"github", `{"data":{"repository":null},"errors":[{"message":"Resource not accessible"}]}`, nil},
		"github, no ticket":  {"github", `{"data":{"repository":null}}`, nil},
		"gitlab, not a list": {"gitlab", `{"message":"404"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(c.answer)) }))
			defer s.Close()
			tr := &tracker{conn: config.Connection{Type: c.kind, Flavor: "data-center"}, endpoint: s.URL, project: "a/b", token: "x"}
			got, err := tr.editors(t.Context(), domain.Issue{Identifier: "7"}, "ann")
			if !slices.Equal(got, c.want) || (err != nil) != (c.want == nil) {
				t.Errorf("%q %v", got, err)
			}
		})
	}
}
