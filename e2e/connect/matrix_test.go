package connect

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/e2e/connect/stub"
)

// source is a tracker with one ticket that has no plan, and target a forge with one repo.
type source struct {
	conn   m
	token  string
	labels []string
	job    string // the name that the guide promises
	todo   func() bool
	review func() bool
	bad    func() []string // calls that the public description does not have
	done   func() bool     // closed after the merge
}

type target struct {
	conn  m
	token string
	repo  string
	pulls func() []change
	merge func(id int) // as a person
}

const ask = "3 times 4 should be 12"

func jiraSource(cloud bool) func(t *testing.T) source {
	return func(t *testing.T) source {
		s := stub.NewJira(t, cloud, "/jira")
		s.Page = 1
		flavor, key := "data-center", "MY_APP2-1234" // a server may allow an underscore
		if cloud {
			flavor, key = "cloud", "APP2-1234"
		}
		project, _, _ := strings.Cut(key, "-")
		s.Items = []*stub.Item{{Key: key, Title: "times.sh is wrong", Body: ask, Author: "ann", Status: "To Do", Labels: []string{"factory"}},
			{Key: project + "-1", Title: "not for us", Body: ask, Author: "ann", Status: "To Do"}}
		return source{m{"type": "jira", "flavor": flavor, "url": s.URL, "path": project}, s.Token, []string{"factory"}, key,
			func() bool { return s.Status(key) == "To Do" }, func() bool { return s.Status(key) == "In Review" && s.Status(project+"-1") == "To Do" }, func() []string { return s.Bad },
			func() bool {
				return s.Status(key) == "Done" && len(s.Comments) > 0 && strings.Contains(s.Comments[len(s.Comments)-1], "every request")
			}}
	}
}

func linearSource(t *testing.T) source {
	s := stub.NewLinear(t)
	s.Page = 1
	s.Items = []*stub.Item{{Key: "ENG-1234", Title: "times.sh is wrong", Body: ask, Author: "ann", Status: "Todo", Labels: []string{"factory"}},
		{Key: "ENG-1", Title: "not for us", Body: ask, Author: "ann", Status: "Todo"}}
	return source{m{"type": "linear", "url": s.URL, "path": "ENG"}, s.Token, []string{"factory"}, "ENG-1234",
		func() bool { return s.Status("ENG-1234") == "Todo" }, func() bool { return s.Status("ENG-1234") == "In Review" && s.Status("ENG-1") == "Todo" }, func() []string { return s.Bad },
		func() bool { return s.Status("ENG-1234") == "Done" && s.Status("ENG-1") == "Todo" }}
}

func githubSource(t *testing.T) source {
	s := stub.NewGitHub(t)
	const repo = "Acme-Inc/web.site_2"
	s.Commit(repo, "main", code)
	s.Issues[repo] = []stub.Issue{{Number: 1234, Title: "times.sh is wrong", Body: ask, Author: "ann", Labels: []string{"factory", "web"}, State: "open"},
		{Number: 1, Title: "not for us", Body: ask, Author: "ann", Labels: []string{"factory"}, State: "open"}}
	has := func(l string) func() bool { return func() bool { return slices.Contains(s.Issues[repo][0].Labels, l) } }
	return source{m{"type": "github", "url": s.URL, "path": repo}, s.Token, []string{"factory", "web"}, jobName(repo, 1234), // two labels make it a search
		has("factory"), has("proofmill-review"), func() []string { return nil },
		func() bool {
			return s.Issues[repo][0].State == "closed" && s.Issues[repo][1].State == "open" && has("proofmill-done")()
		}}
}

func (p place) source(t *testing.T) source {
	n := p.issue(ask)
	conn := p.conn()
	conn["path"] = p.repo
	has := func(l string) func() bool { return func() bool { return slices.Contains(p.labels(n), l) } }
	return source{conn, p.token, []string{"factory"}, jobName(p.repo, n), has("factory"), has("proofmill-review"), func() []string { return nil }, has("proofmill-done")}
}

func githubTarget(t *testing.T) target {
	s := stub.NewGitHub(t)
	const repo = "Acme-Inc/code.base_2"
	s.Commit(repo, "main", code)
	return target{m{"type": "github", "url": s.URL}, s.Token, repo, func() (out []change) {
		for _, p := range s.Pulls[repo] {
			out = append(out, change{p.Number, p.HeadRef, p.Body, "open"})
		}
		return
	}, func(int) { s.Pulls[repo][0].Merged, s.Pulls[repo][0].State = true, "closed" }}
}

func (p place) target() target { return target{p.conn(), p.token, p.repo, p.pulls, p.merge} }

// pair brings one ticket from a tracker to a forge: a model plans once, a person approves this plan,
// and exactly this plan is built once.
func pair(t *testing.T, from source, to target) {
	t.Helper()
	f := planning(t, func() m { return m{} }, "", to.repo)
	f.env = []string{"PROOFMILL_IN=" + from.token, "PROOFMILL_OUT=" + to.token}
	conns := f.config["connections"].(m)
	for name, conn := range map[string]m{"in": from.conn, "out": to.conn} {
		conn["token"] = conns[name].(m)["token"]
		conns[name] = conn
	}
	f.config["routes"].([]any)[0].(m)["from"].(m)["labels"] = from.labels
	if out, err := f.run(t, "doctor"); err != nil {
		t.Fatal("doctor:", err, out)
	}
	out, _ := f.run(t, "run")
	if n, _ := f.plans(t, from.job); n != 1 || len(to.pulls()) != 0 || !from.todo() {
		t.Fatalf("%d plans for %s, %d requests, still to do: %v: %s", n, from.job, len(to.pulls()), from.todo(), out)
	}
	scope := f.approve(t, from.job)
	for i := range 2 {
		if out, err := f.run(t, "run"); err != nil {
			t.Fatal(err, out)
		}
		got := to.pulls()
		if len(got) != 1 || got[0].branch != "proofmill/"+from.job || !strings.Contains(got[0].body, scope) {
			t.Fatalf("run %d after the approval of %q for %s: %+v", i+1, scope, from.job, got)
		}
	}
	if n, _ := f.plans(t, ""); n != 1 || !from.review() || len(from.bad()) > 0 {
		t.Errorf("%d plans, moved to review: %v, calls outside the API: %v", n, from.review(), from.bad())
	}

	// A person merges, and the next run closes the ticket.
	to.merge(to.pulls()[0].id)
	for range 2 {
		if out, err := f.run(t, "run"); err != nil || !from.done() || len(from.bad()) > 0 {
			t.Fatalf("closed: %v, calls outside the API: %v: %v %s", from.done(), from.bad(), err, out)
		}
	}
}

// Every tracker with every forge that this machine can run without GitLab, whose pairs are in TestGitLab.
func TestEveryPair(t *testing.T) {
	short(t)
	s := startGitea(t)
	for from, tracker := range map[string]func(*testing.T) source{"jira data center": jiraSource(false), "jira cloud": jiraSource(true), "linear": linearSource, "github": githubSource,
		"gitea": func(t *testing.T) source { return giteaPlace(t, s, "Tickets_"+random()).source(t) }} {
		for to, forge := range map[string]func(*testing.T) target{"github": githubTarget,
			"gitea": func(t *testing.T) target { return giteaPlace(t, s, "Code."+random()).target() }} {
			t.Run(fmt.Sprintf("%s to %s", from, to), func(t *testing.T) {
				t.Parallel()
				pair(t, tracker(t), forge(t))
			})
		}
	}
}
