package connect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/e2e/connect/stub"
)

// Feature 1: the same event three times is one job, for every tracker, judged by the forge.
func TestSameEventThreeTimes(t *testing.T) {
	short(t)
	gitea := startGitea(t)

	jira := func(cloud bool) func(t *testing.T) (m, string, m, func(), func() string) {
		return func(t *testing.T) (m, string, m, func(), func() string) {
			s := stub.NewJira(t, cloud)
			s.Page = 1 // every search needs several pages
			for _, k := range []string{"KAN-1", "KAN-2", "KAN-3"} {
				s.Items = append(s.Items, &stub.Item{Key: k, Title: "times.sh is wrong", Body: body, Author: "ann", Status: "To Do", Labels: []string{"factory"}})
			}
			s.Items[2].Labels = nil // must stay untouched
			flavor := "data-center"
			if cloud {
				flavor = "cloud"
				for _, i := range s.Items {
					i.Body = planOnly
				}
			}
			return m{"type": "jira", "flavor": flavor, "url": s.URL, "path": "KAN"}, s.Token, m{"labels": []string{"factory"}},
				func() {
					for _, i := range s.Items {
						i.Status = "To Do"
					}
				}, func() string {
					if len(s.Bad) > 0 {
						return "calls outside the documented API: " + strings.Join(s.Bad, "; ")
					}
					if a, b := s.Status("KAN-1"), s.Status("KAN-3"); a != "In Review" || b != "To Do" {
						return "statuses " + a + ", " + b
					}
					return ""
				}
		}
	}
	for name, c := range map[string]struct {
		setup func(t *testing.T) (conn m, token string, from m, again func(), problem func() string)
		want  []string
	}{
		"jira data center": {jira(false), []string{"proofmill/KAN-1", "proofmill/KAN-2"}},
		"jira cloud":       {jira(true), []string{"proofmill/KAN-1", "proofmill/KAN-2"}},
		"linear": {func(t *testing.T) (m, string, m, func(), func() string) {
			s := stub.NewLinear(t)
			s.Page = 1
			for _, k := range []string{"ENG-1", "ENG-2", "ENG-3"} {
				s.Items = append(s.Items, &stub.Item{Key: k, Title: "times.sh is wrong", Body: body, Author: "ann", Status: "Todo", Labels: []string{"factory"}})
			}
			s.Items[2].Labels = nil
			return m{"type": "linear", "url": s.URL, "path": "ENG"}, s.Token, m{"labels": []string{"factory"}},
				func() {
					for _, i := range s.Items {
						i.Status = "Todo"
					}
				}, func() string {
					if len(s.Bad) > 0 {
						return "unknown calls: " + strings.Join(s.Bad, "; ")
					}
					if a := s.Status("ENG-1"); a != "In Review" {
						return "status " + a
					}
					return ""
				}
		}, []string{"proofmill/ENG-1", "proofmill/ENG-2"}},
		"github issues": {func(t *testing.T) (m, string, m, func(), func() string) {
			s := stub.NewGitHub(t)
			s.Commit("acme/plans", "main", code)
			s.Issues["acme/plans"] = []stub.Issue{
				{Number: 1, Title: "times.sh is wrong", Body: body, Author: "ann", Labels: []string{"factory"}, State: "open"},
				{Number: 2, Title: "times.sh is wrong", Body: body, Author: "dependabot[bot]", Labels: []string{"factory"}, State: "open"},
				{Number: 3, Title: "a pull request", Body: body, Author: "ann", Labels: []string{"factory"}, State: "open", IsPull: true},
				{Number: 4, Title: "no label", Body: body, Author: "ann", State: "open"}}
			return m{"type": "github", "url": s.URL, "path": "acme/plans"}, s.Token, m{"labels": []string{"factory"}}, func() {}, func() string { return "" }
		}, []string{"proofmill/acme-plans-1", "proofmill/acme-plans-2"}},
		"gitea issues": {func(t *testing.T) (m, string, m, func(), func() string) {
			repo := giteaRepo(t, gitea, "issues-"+random())
			var label struct{ ID int }
			gitea.must(t, "POST", "/repos/"+repo+"/labels", m{"name": "factory", "color": "#00ff00"}, &label)
			for _, labels := range [][]int{{label.ID}, {label.ID}, {}} {
				gitea.must(t, "POST", "/repos/"+repo+"/issues", m{"title": "times.sh is wrong", "body": body, "labels": labels}, nil)
			}
			return m{"type": "gitea", "url": gitea.url, "path": repo}, gitea.token, m{"labels": []string{"factory"}},
				func() {
					gitea.must(t, "PUT", "/repos/"+repo+"/issues/1/labels", m{"labels": []int{label.ID}}, nil)
				}, func() string {
					var i struct{ Labels []struct{ Name string } }
					gitea.must(t, "GET", "/repos/"+repo+"/issues/1", nil, &i)
					if len(i.Labels) != 1 || i.Labels[0].Name != "proofmill-review" {
						return "labels are not proofmill-review"
					}
					return ""
				}
		}, nil}, // the names hold the random repo
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, token, from, again, problem := c.setup(t)
			repo := giteaRepo(t, gitea, "code-"+random())
			f := newFactory(t, conn, m{"type": "gitea", "url": gitea.url}, token, gitea.token, from, []string{repo}, fix)
			if out, err := f.run(t, "doctor"); err != nil {
				t.Fatal(err, out)
			}
			for i := range 3 {
				if out, err := f.run(t, "run"); err != nil {
					t.Fatal(err, out)
				}
				// In run 2 the orchestrator still counts the first run and does not start the job again.
				if p := problem(); p != "" && i != 1 {
					t.Errorf("after run %d: %s", i+1, p)
				}
				if files := f.holds(token); len(files) > 0 {
					t.Error("the token of the tracker is in", files)
				}
				again() // the tracker shows the ticket as new once more
				if i == 1 {
					f.forget(t)
				}
			}
			pulls := giteaPulls(t, gitea, repo)
			if len(pulls) != 2 {
				t.Fatalf("want 2 requests for 2 tickets, got %+v", pulls)
			}
			got := map[string]bool{pulls[0].Head.Ref: true, pulls[1].Head.Ref: true}
			for _, w := range c.want {
				if !got[w] {
					t.Errorf("no branch %s in %v", w, got)
				}
			}
			if !strings.Contains(pulls[0].Body, "3 times 4 is 12") || !strings.Contains(pulls[0].Body, conn["url"].(string)) {
				t.Error("the request has no evidence or no link to the ticket:", pulls[0].Body)
			}
		})
	}
}

// Off switch and status names, on the tracker that needs no repo.
func TestIntakeSettings(t *testing.T) {
	short(t)
	g := stub.NewGitHub(t)
	g.Commit("acme/app", "main", code)
	s := stub.NewJira(t, false)
	s.Statuses = []string{"Bereit", "Prüfung", "Fertig"}
	s.Items = []*stub.Item{{Key: "KAN-1", Title: "wrong", Body: strings.ReplaceAll(body, "```yaml", "{code:yaml}"), Author: "ann", Status: "Bereit"}}
	f := newFactory(t, m{"type": "jira", "flavor": "data-center", "url": s.URL, "path": "KAN"}, m{"type": "github", "url": g.URL}, s.Token, g.Token, m{}, []string{"acme/app"}, fix)
	features := f.config["features"].(m)

	features["intake"] = m{"on": false}
	if out, err := f.run(t, "run"); err == nil || !strings.Contains(out, "intake is off") || len(s.Calls)+len(g.Pulls["acme/app"]) > 0 {
		t.Errorf("off: %v %s %v", err, out, s.Calls)
	}
	// Control: with the default names this Jira refuses the search, and no job starts.
	features["intake"] = m{"on": true}
	if out, _ := f.run(t, "run"); len(g.Pulls["acme/app"]) > 0 || len(s.Bad) == 0 {
		t.Error("the default names worked:", out)
	}
	s.Bad = nil
	features["intake"] = m{"on": true, "statuses": m{"in": m{"todo": "Bereit", "review": "Prüfung", "done": "Fertig"}}}
	if out, err := f.run(t, "run"); err != nil {
		t.Error(err, out)
	}
	if len(g.Pulls["acme/app"]) != 1 || s.Status("KAN-1") != "Prüfung" || len(s.Bad) > 0 {
		t.Errorf("%d requests, status %s, bad calls %v", len(g.Pulls["acme/app"]), s.Status("KAN-1"), s.Bad)
	}
	log, _ := os.ReadFile(filepath.Join(f.dir, "data", "audit.jsonl"))
	if !strings.Contains(string(log), "KAN-1") {
		t.Error("the job is not in the audit log")
	}
}

// Gitea leaves an unknown label out of a query without a word, and it knows the labels of the repo
// only. A ticket without the label must not become a job because of that.
func TestGiteaLabels(t *testing.T) {
	short(t)
	s := startGitea(t)
	repo := giteaRepo(t, s, "code")
	s.must(t, "POST", "/orgs", m{"username": "acme"}, nil)
	s.must(t, "POST", "/orgs/acme/repos", m{"name": "plans", "auto_init": true, "default_branch": "main"}, nil)
	label := func(path, name string) int {
		var l struct{ ID int }
		s.must(t, "POST", path+"/labels", m{"name": name, "color": "#00ff00"}, &l)
		return l.ID
	}
	factory, web, backend := label("/repos/acme/plans", "factory"), label("/repos/acme/plans", "web"), label("/orgs/acme", "backend")
	for _, labels := range [][]int{{factory}, {factory, web}, {web}, {factory, backend}} {
		s.must(t, "POST", "/repos/acme/plans/issues", m{"title": "times.sh is wrong", "body": body, "labels": labels}, nil)
	}
	run := func(labels ...string) (string, error) {
		return newFactory(t, m{"type": "gitea", "url": s.url, "path": "acme/plans"}, m{"type": "gitea", "url": s.url}, s.token, s.token, m{"labels": labels}, []string{repo}, fix).run(t, "run")
	}
	if out, err := run("factory", "backend"); err == nil || !strings.Contains(out, "backend") || len(giteaPulls(t, s, repo)) != 0 {
		t.Error("a label of the organization let tickets in:", err, out)
	}
	if out, err := run("factory", "web"); err != nil {
		t.Fatal(err, out)
	}
	if p := giteaPulls(t, s, repo); len(p) != 1 || p[0].Head.Ref != "proofmill/acme-plans-2" {
		t.Errorf("control: want issue 2 only: %+v", p)
	}
	// As the first label it is a status, and Sortie checks that itself.
	out, err := run("backend")
	for _, p := range giteaPulls(t, s, repo) {
		if p.Head.Ref != "proofmill/acme-plans-2" && p.Head.Ref != "proofmill/acme-plans-4" {
			t.Error("a ticket without the first label became a job:", p.Head.Ref, err, out)
		}
	}
}
