package afterwards

import (
	"encoding/json"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

// The config says acme/app, and the forge writes the address as its owner spells the name.
func TestUndoKnowsTheRepoInAnySpelling(t *testing.T) {
	c := &config.Config{Connections: map[string]config.Connection{"f": {Type: "gitea", URL: "https://Git.example.com"}}, Routes: make([]config.Route, 1)}
	c.Routes[0].To.Connection, c.Routes[0].To.Repos = "f", []string{"acme/app"}
	record := func(action string, detail any) audit.Record {
		b, _ := json.Marshal(detail)
		return audit.Record{Job: "acme-app-7", Action: action, Detail: b}
	}
	for url, ok := range map[string]bool{"https://git.example.com/Acme/App/pulls/9": true, "https://git.example.com/acme/app-two/pulls/9": false} {
		j, err := findJob(c, []audit.Record{record("plan", map[string]any{"plan": contract.Plan{Changes: []contract.Change{{Repo: "acme/app"}}}}),
			record("job.opened", map[string]any{"result": map[string]any{"requests": []string{url}}})}, "acme-app-7")
		if (err == nil) != ok || ok && (len(j.requests) != 1 || j.requests[0].repo != "acme/app") {
			t.Errorf("%s: %+v %v", url, j, err)
		}
	}
}
