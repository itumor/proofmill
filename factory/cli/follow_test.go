package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	_ "github.com/itumor/proofmill/internal/tracker/jira"
	"github.com/itumor/proofmill/internal/waittest"
)

// A run looks at the start, while its jobs work, and at the end.
func TestARunFollowsTheRequests(t *testing.T) {
	old := followEvery
	defer func() { followEvery = old }()
	asked := make(chan string, 99)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/pulls/") {
			select {
			case asked <- r.URL.Path[strings.LastIndex(r.URL.Path, "/"):]:
			default: // the test is not listening, and the same question comes again
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	t.Setenv("PROOFMILL_TEST_X", "x")
	r := config.Route{}
	r.From.Connection, r.To.Connection, r.To.Repos = "forge", "forge", []string{"team/app"}
	e := command.Env{Data: t.TempDir(), Actor: "test", Config: &config.Config{Dir: t.TempDir(), Routes: []config.Route{r}, Features: map[string]config.Feature{"audit": {On: true}},
		Connections: map[string]config.Connection{"forge": {Type: "gitea", URL: s.URL, Token: "env:" + "PROOFMILL_TEST_X"}}}}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		t.Fatal(err)
	}
	opened := func(n string) {
		if _, err := log.Append("x", "plan", "J-"+n, map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "team/app"}}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := log.Append("x", "job.opened", "J-"+n, map[string]any{"result": map[string]any{"requests": []string{s.URL + "/team/app/pulls/" + n}}}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when, n string) {
		t.Helper()
		for waittest.Receive(t, asked, "a question "+when) != "/"+n {
		}
	}
	followEvery = time.Millisecond
	opened("1")
	done := followMerges(t.Context(), e, false, nil)
	want("at the start", "1")
	opened("2")
	want("while the jobs work", "2")
	done()

	for len(asked) > 0 {
		<-asked
	}
	followEvery = time.Hour
	done = followMerges(t.Context(), e, false, nil)
	opened("3")
	done()
	want("at the end", "3")
}

// A missing status would show only after the first merge.
func TestDoctorFindsAStatusThatCannotBeSet(t *testing.T) {
	j := stub.NewJira(t, false)
	forge := httptest.NewServer(http.NotFoundHandler())
	defer forge.Close()
	t.Setenv("PROOFMILL_TEST_X", j.Token)
	no := false
	for _, c := range []struct {
		done string
		set  *bool
		bad  bool
	}{{"Done", nil, false}, {"Finished", nil, true}, {"Finished", &no, false}} {
		r := config.Route{CloseTicket: c.set}
		r.From.Connection, r.From.Labels, r.To.Connection, r.To.Repos = "jira", []string{"factory"}, "forge", []string{"team/app"}
		conf := &config.Config{Dir: t.TempDir(), Routes: []config.Route{r}, Connections: map[string]config.Connection{
			"jira":  {Type: "jira", Flavor: "data-center", URL: j.URL, Path: "KAN", Token: "env:" + "PROOFMILL_TEST_X"},
			"forge": {Type: "gitea", URL: forge.URL, Token: "env:" + "PROOFMILL_TEST_X"}},
			Features: map[string]config.Feature{"intake": {On: true, Settings: map[string]any{"on": true, "statuses": map[string]any{"jira": map[string]any{"done": c.done}}}}}}
		got := strings.Join(live(t.Context(), conf), "\n")
		if strings.Contains(got, `cannot close a ticket on jira after the merge: KAN has no status "Finished"`) != c.bad || strings.Contains(got, "cannot read tickets") {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
