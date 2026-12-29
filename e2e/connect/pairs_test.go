package connect

import (
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/e2e/connect/stub"
)

// two changes the same file in two repos.
func two(first, second string) string {
	return "Both services are wrong.\n\n{code:yaml}\n" + strings.Replace(planOnly, "  files: [times.sh]\n",
		"  changes:\n    - { repo: "+first+", files: [times.sh] }\n    - { repo: "+second+", files: [times.sh] }\n", 1) + "{code}\n"
}

// Phase 3: whole jobs from a tracker to a forge. GitHub and Jira are stubs with the documented API
// and real git; TestGitLab has the pairs with a real GitLab.
func TestPairs(t *testing.T) {
	short(t)
	t.Run("GitHub issues to GitHub, ticket and code in one repo", func(t *testing.T) {
		t.Parallel()
		g := stub.NewGitHub(t)
		g.Commit("acme/app", "main", code)
		g.Issues["acme/app"] = []stub.Issue{{Number: 7, Title: "times.sh is wrong", Body: body, Author: "ann", Labels: []string{"factory"}, State: "open"}}
		f := newFactory(t, m{"type": "github", "url": g.URL, "path": "acme/app"}, m{"type": "github", "url": g.URL}, g.Token, g.Token, m{"labels": []string{"factory"}}, []string{"acme/app"}, fix)
		for range 2 {
			if out, err := f.run(t, "run"); err != nil {
				t.Fatal(err, out)
			}
		}
		p := g.Pulls["acme/app"]
		if len(p) != 1 || p[0].HeadRef != "proofmill/acme-app-7" || !strings.Contains(p[0].Body, "3 times 4 is 12") || !strings.Contains(p[0].Body, "/acme/app/issues/7") {
			t.Fatalf("%+v", p)
		}
		if l := g.Issues["acme/app"][0].Labels; !slices.Contains(l, "proofmill-review") {
			t.Error("the issue did not move on:", l)
		}
	})
	t.Run("one Jira ticket, two repos on GitHub", func(t *testing.T) {
		t.Parallel()
		for _, cloud := range []bool{false, true} {
			g := stub.NewGitHub(t)
			g.Commit("acme/web", "main", code)
			g.Commit("acme/api", "main", code)
			s := stub.NewJira(t, cloud)
			text, flavor := two("acme/web", "acme/api"), "data-center"
			if cloud { // its text is a document, where the stub puts all of it in one code block
				text, flavor = strings.TrimSuffix(text[strings.Index(text, "proofmill-plan"):], "{code}\n"), "cloud"
			}
			s.Items = []*stub.Item{{Key: "KAN-1", Title: "wrong", Body: text, Author: "ann", Status: "To Do"}}
			f := newFactory(t, m{"type": "jira", "flavor": flavor, "url": s.URL, "path": "KAN"}, m{"type": "github", "url": g.URL}, s.Token, g.Token, m{}, []string{"acme/web", "acme/api"}, fix)
			f.config["routes"].([]any)[0].(m)["to"].(m)["order"] = []string{"acme/api", "acme/web"}
			for range 2 {
				if out, err := f.run(t, "run"); err != nil {
					t.Fatal(flavor, err, out)
				}
			}
			web, api := g.Pulls["acme/web"], g.Pulls["acme/api"]
			if len(web) != 1 || len(api) != 1 || !strings.Contains(web[0].Body, "Merge first: ") || strings.Contains(api[0].Body, "Merge first: ") {
				t.Fatalf("%s: %+v %+v", flavor, web, api)
			}
			if s.Status("KAN-1") != "In Review" || len(s.Bad) > 0 {
				t.Error(flavor, s.Status("KAN-1"), s.Bad)
			}
		}
	})
}

// The token may not change issues, so the ticket never moves on. The factory tries that once in each
// run, says so, and does not hammer the tracker.
func TestATrackerThatRefusesIsAskedPolitely(t *testing.T) {
	short(t)
	g := stub.NewGitHub(t)
	g.LabelsRefused = true
	g.Commit("acme/app", "main", code)
	g.Issues["acme/app"] = []stub.Issue{{Number: 7, Title: "times.sh is wrong", Body: body, Author: "ann", Labels: []string{"factory"}, State: "open"}}
	f := newFactory(t, m{"type": "github", "url": g.URL, "path": "acme/app"}, m{"type": "github", "url": g.URL}, g.Token, g.Token, m{"labels": []string{"factory"}}, []string{"acme/app"}, fix)
	for i := range 3 {
		before := len(g.Calls)
		out, _ := f.run(t, "run")
		if n := len(g.Calls) - before; n > 60 {
			t.Fatalf("run %d made %d calls: %v", i+1, n, g.Calls[before:before+60])
		}
		if !strings.Contains(out, "handoff transition failed") {
			t.Error("nobody hears about the refusal:", out)
		}
	}
	if len(g.Pulls["acme/app"]) != 1 {
		t.Errorf("%+v", g.Pulls["acme/app"])
	}
}

func jiraToGitLab(t *testing.T, s *server, ca, token string, web, api string, mrs func(repo string) []mr) {
	j := stub.NewJira(t, false)
	j.Items = []*stub.Item{{Key: "KAN-1", Title: "wrong", Body: two(web, api), Author: "ann", Status: "To Do"}}
	f := newFactory(t, m{"type": "jira", "flavor": "data-center", "url": j.URL, "path": "KAN"}, m{"type": "gitlab", "url": s.url, "ca_file": ca}, j.Token, token, m{}, []string{web, api}, fix)
	f.config["routes"].([]any)[0].(m)["to"].(m)["order"] = []string{api, web}
	for range 2 {
		if out, err := f.run(t, "run"); err != nil {
			t.Fatal(err, out)
		}
	}
	w, a := mrs(web), mrs(api)
	if len(w) != 1 || len(a) != 1 || !strings.Contains(w[0].Description, "Merge first: "+a[0].URL) {
		t.Fatalf("%+v %+v", w, a)
	}
	if j.Status("KAN-1") != "In Review" || len(j.Bad) > 0 {
		t.Error(j.Status("KAN-1"), j.Bad)
	}
}
