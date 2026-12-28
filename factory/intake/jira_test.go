package intake

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/e2e/connect/stub"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/registry"
	_ "github.com/sortie-ai/sortie/internal/tracker/jira"
)

// Contract tests for Jira Data Center (feature 16), written from Atlassian's public pages:
//
//	[REST]  https://docs.atlassian.com/software/jira/docs/api/REST/9.17.0/
//	[PAT]   https://confluence.atlassian.com/enterprise/using-personal-access-tokens-1026032365.html
//	[LIMIT] https://confluence.atlassian.com/adminjiraserver/adjusting-your-code-for-rate-limiting-987143384.html
//
// The server is a stub with these shapes, not a Jira.

func jiraIntake(t *testing.T, s *stub.Tracker, flavor string, statuses map[string]any) (*tracker, domain.TrackerAdapter) {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_TOKEN", s.Token)
	t.Setenv("PROOFMILL_TRACKER_TOKEN", "") // Workflow sets it; this restores it
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"j": {Type: "jira", Flavor: flavor, URL: s.URL + "/", Token: "env:PROOFMILL_TEST_TOKEN", Path: "KAN"}}},
		Settings: map[string]any{"statuses": map[string]any{"j": statuses}}}
	e.Route.From.Connection, e.Route.From.Labels, e.Route.To.Repos = "j", []string{"factory"}, []string{"o/r"}
	in, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := in.Workflow(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := flow["tracker"].(map[string]any)
	if strings.Contains(fmt.Sprint(flow), s.Token) {
		t.Error("the workflow holds the token")
	}
	c["api_key"] = os.ExpandEnv(c["api_key"].(string)) // as the orchestrator does
	make, err := registry.Trackers.Get("jira")
	if err != nil {
		t.Fatal(err)
	}
	a, err := make(c)
	if err != nil {
		t.Fatal(err)
	}
	return in.(*tracker), a
}

func TestJiraDataCenterContract(t *testing.T) {
	s := stub.NewJira(t, false)
	s.Statuses = []string{"Bereit", "In Prüfung", "Fertig"}
	for i := range 7 {
		s.Items = append(s.Items, &stub.Item{Key: fmt.Sprintf("KAN-%d", i+1), Title: "t", Body: "h2. Text\n{code}\n" + planLines + "{code}", Author: "ann", Status: "Bereit", Labels: []string{"factory"}})
	}
	s.Items[6].Labels = nil
	s.Page = 2 // [REST] search: a higher maxResults than the server allows is cut
	in, a := jiraIntake(t, s, "data-center", map[string]any{"todo": "Bereit", "review": "In Prüfung", "done": "Fertig"})

	issues, err := a.FetchCandidateIssues(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var keys, starts []string
	for _, i := range issues {
		keys = append(keys, i.Identifier)
	}
	for _, c := range s.Calls { // [REST] Pagination: startAt is the index of the first item
		if !strings.HasPrefix(c, "GET /rest/api/2/search?") {
			t.Error("not REST v2:", c)
		}
		_, after, _ := strings.Cut(c, "startAt=")
		starts = append(starts, after)
	}
	if want := []string{"KAN-1", "KAN-2", "KAN-3", "KAN-4", "KAN-5", "KAN-6"}; !slices.Equal(keys, want) || !slices.Equal(starts, []string{"0", "2", "4"}) {
		t.Errorf("keys %v, startAt %v", keys, starts)
	}

	// The author is the creator, because the reporter can be edited. [LIMIT] 429 with Retry-After.
	s.Limited = 2
	ticket, plan, err := in.Ticket(t.Context(), issues[0])
	if err != nil || ticket.Author != "ann" || ticket.Key != "KAN-1" || ticket.URL != s.URL+"/browse/KAN-1" || plan == nil || plan.Changes[0].Repo != "o/r" {
		t.Errorf("%+v %+v %v", ticket, plan, err)
	}

	// [REST] transitions: POST the id whose target has the configured name; 204 on success.
	if err := a.TransitionIssue(t.Context(), issues[0].ID, in.status["review"]); err != nil || s.Status("KAN-1") != "In Prüfung" {
		t.Error(err, s.Status("KAN-1"))
	}
	if len(s.Bad) > 0 {
		t.Error("calls that the documented API refuses:", s.Bad)
	}
}

// Controls: the stub refuses what a Data Center refuses, so the test above can fail.
func TestJiraDataCenterControls(t *testing.T) {
	s := stub.NewJira(t, false)
	_, a := jiraIntake(t, s, "data-center", nil)
	s.Token = "another" // [PAT] only the exact token in "Authorization: Bearer"
	if _, err := a.FetchCandidateIssues(t.Context()); err == nil {
		t.Error("a wrong token worked")
	}
	s = stub.NewJira(t, false)
	s.Items = []*stub.Item{{Key: "KAN-1", Title: "t", Author: "ann", Status: "To Do", Labels: []string{"factory"}}}
	_, a = jiraIntake(t, s, "data-center", map[string]any{"todo": "No such status"})
	if _, err := a.FetchCandidateIssues(t.Context()); err == nil || len(s.Bad) != 1 || !strings.Contains(s.Bad[0], "No such status") {
		t.Error("an unknown status worked:", err, s.Bad)
	}
	s = stub.NewJira(t, false)
	s.Token = "user:" + "password" // Cloud needs this form; the API of Cloud is not on this server
	_, a = jiraIntake(t, s, "cloud", nil)
	if _, err := a.FetchCandidateIssues(t.Context()); err == nil || len(s.Bad) != 1 || !strings.Contains(s.Bad[0], "/rest/api/3/") {
		t.Error("the Cloud API worked on a Data Center:", err, s.Bad)
	}
}
