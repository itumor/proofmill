package connect

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/policy"
	"github.com/sortie-ai/sortie/factory/intake"
	"github.com/sortie-ai/sortie/factory/ports"
	_ "github.com/sortie-ai/sortie/internal/scm/gitea"
	_ "github.com/sortie-ai/sortie/internal/scm/gitlab"
)

// place is one project on a real server that has the tickets and the code.
type place struct {
	repo    string
	conn    func() m
	token   string
	issue   func(text string) int
	edit    func(n int, text string)
	open    func(n int, yes bool)
	label   func(n int, names ...string) // instead of all others
	labels  func(n int) []string
	pulls   func() []change // oldest first
	close   func(id int)
	merge   func(id int)
	address func(n int) string
}

type change struct {
	id                  int
	branch, body, state string // state: open, merged, closed
}

func (p place) of(branch string) (out []change) {
	for _, c := range p.pulls() {
		if c.branch == branch {
			out = append(out, c)
		}
	}
	return
}

// A planner that is never satisfied: each call gives another plan, so a second call for one ticket
// cannot hide. The same command is the writer, and it leaves the bug in when the ticket says so.
const planOrWrite = `if [ -f PROMPT.md ]; then
cat > plan.json <<END
{"scope":"Multiply, version $(cat /proc/sys/kernel/random/uuid)","changes":[{"repo":"REPO","files":["times.sh"]}],"risk_class":"code",
"acceptance_checks":[{"name":"unit test","command":"sh test.sh"}],"expected_result":"sh test.sh passes"}
END
elif ! grep -q LEAVEIT /work/job/ticket.json; then sed -i 's/+/*/' times.sh; fi`

const policyFile = `version: 1
login: { issuer: "http://127.0.0.1:1", client_id: x }
plan_approval: [code]
people:
  - { id: paul@example.com, role: approver }
  - { id: ann@example.com, also: [ann, account-ann, factory, root] } # whoever writes the tickets of these tests
`

func (f *factory) records(t *testing.T) []audit.Record {
	t.Helper()
	recs, err := audit.Read(audit.File(filepath.Join(f.dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// plans counts how often a model was asked for a plan, and returns the scope of the newest one.
func (f *factory) plans(t *testing.T, job string) (n int, scope string) {
	for _, r := range f.records(t) {
		var d struct{ Plan struct{ Scope string } }
		if r.Action == "plan" && (job == "" || r.Job == job) {
			json.Unmarshal(r.Detail, &d)
			n, scope = n+1, d.Plan.Scope
		}
	}
	return
}

// approve answers what the panel offers for a job, and says which plan that was.
func (f *factory) approve(t *testing.T, job string) string {
	t.Helper()
	var offered []policy.Wanted
	for _, w := range policy.Open(f.records(t)) {
		if w.Job == job {
			offered = append(offered, w)
		}
	}
	if len(offered) != 1 {
		t.Fatalf("the panel offers %d plans of %s", len(offered), job)
	}
	log, err := audit.Open(audit.File(filepath.Join(f.dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("paul@example.com", "approval.answer", job, policy.Answered{Hash: offered[0].Hash(), Approve: true, By: "paul@example.com"}); err != nil {
		t.Fatal(err)
	}
	return offered[0].Plan.Scope
}

// planning makes a factory in which a model plans and a person approves.
func planning(t *testing.T, conn func() m, token, repo string) *factory {
	t.Helper()
	f := newFactory(t, conn(), conn(), token, token, m{"labels": []string{"factory"}}, []string{repo}, strings.ReplaceAll(planOrWrite, "REPO", repo))
	stub := m{"harness": "stub", "provider": "stub", "model": "s"}
	f.config["models"] = m{"planner": stub, "writer": stub}
	f.config["features"].(m)["gates"] = m{"on": true, "policy": "policy.yaml"}
	f.config["features"].(m)["sandbox"].(m)["proxy_image"] = worker // doctor asks for the image, and the stub calls no model
	if err := os.WriteFile(filepath.Join(f.dir, "policy.yaml"), []byte(policyFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// lifecycle follows tickets over many runs. The server numbers its tickets, so nothing here may
// mix up number and job.
func lifecycle(t *testing.T, p place) {
	name := func(n int) string { return jobName(p.repo, n) }
	f := planning(t, p.conn, p.token, p.repo)
	// Tickets and code in one connection, as in the guides. Then the tickets need no path.
	delete(f.config["connections"].(m), "out")
	f.config["routes"].([]any)[0].(m)["to"].(m)["connection"] = "in"
	run := func(why string) string {
		t.Helper()
		out, _ := f.run(t, "run") // a refused ticket makes the exit code 1
		if strings.Contains(out, "panic") || strings.Contains(out, "cannot") {
			t.Fatalf("%s: %s", why, out)
		}
		return out
	}
	count := func(when string, n, want int) {
		t.Helper()
		if got, _ := f.plans(t, name(n)); got != want {
			t.Errorf("%s: %d plans for ticket %d, want %d", when, got, n, want)
		}
	}
	requests := func(when string, n, want int) []change {
		t.Helper()
		got := p.of("proofmill/" + name(n))
		if len(got) != want {
			t.Fatalf("%s: %d requests for ticket %d, want %d", when, len(got), n, want)
		}
		return got
	}

	same, edited, closed, refused := p.issue("3 times 4 should be 12"), p.issue("3 times 4 should be 12"), p.issue("3 times 4 should be 12"), p.issue("LEAVEIT")
	all := []int{same, edited, closed, refused}
	first := run("the first run")
	for _, n := range all {
		count("first run", n, 1)
		requests("nobody approved", n, 0)
	}
	if t.Failed() {
		t.Fatal(first)
	}
	run("nothing changed")
	for _, n := range all {
		count("nothing changed", n, 1)
	}

	// Approved, and only then somebody sorts the tickets and raises a limit.
	scope := f.approve(t, name(same))
	p.label(same, "factory", "urgent")
	f.config["limits"].(m)["usd_per_day"] = 50
	f.approve(t, name(refused))
	old := f.approve(t, name(edited)) // the text changes after the approval
	p.edit(edited, "3 times 4 should be 12, and quickly")
	kept := f.approve(t, name(closed)) // closed after the approval
	p.open(closed, false)
	out := run("after the approvals")
	count("approved", same, 1)
	if r := requests("approved", same, 1); !strings.Contains(r[0].body, scope) || !strings.Contains(r[0].body, p.address(same)) {
		t.Errorf("the request does not show the approved plan %q or its ticket: %s", scope, r[0].body)
	}
	if l := p.labels(same); !slices.Contains(l, "proofmill-review") || !slices.Contains(l, "urgent") || slices.Contains(l, "factory") {
		t.Error("labels after the request:", l)
	}
	count("edited after the approval", edited, 2)
	requests("the approval was for another text", edited, 0)
	requests("closed", closed, 0)
	requests("the check fails", refused, 0)
	if t.Failed() {
		t.Log(out)
	}

	p.open(closed, true)
	if now := f.approve(t, name(edited)); now == old {
		t.Error("the panel offers the plan of the old text")
	}
	run("reopened")
	count("reopened", closed, 1)
	if r := requests("reopened", closed, 1); !strings.Contains(r[0].body, kept) {
		t.Errorf("not the plan that was approved before the ticket was closed: %s", r[0].body)
	}
	requests("approved again", edited, 1)
	count("refused, and run again", refused, 1)
	if l := p.labels(refused); !slices.Contains(l, "factory") {
		t.Error("a refused ticket moved on:", l)
	}

	// People close and merge the requests, and put the tickets back.
	p.close(requests("closing", same, 1)[0].id)
	p.merge(requests("merging", closed, 1)[0].id)
	p.edit(edited, "a text after the request")
	total, _ := f.plans(t, "")
	for _, when := range []string{"put back", "put back without the data folder"} {
		for _, n := range []int{same, edited, closed} {
			p.open(n, true) // a merge may have closed it
			p.label(n, "factory")
		}
		if when != "put back" {
			f.forget(t)
			p.open(refused, false)
			total = 0
		}
		out := run(when)
		for _, n := range []int{same, edited, closed} {
			requests(when, n, 1)
			if l := p.labels(n); !slices.Contains(l, "proofmill-review") {
				t.Errorf("%s: ticket %d has the labels %v: %s", when, n, l, out)
			}
		}
		if got, _ := f.plans(t, ""); got != total {
			t.Errorf("%s: somebody paid for %d plans that nobody needs", when, got-total)
		}
	}
}

func giteaPlace(t *testing.T, s *server, name string) place {
	t.Helper()
	repo := giteaRepo(t, s, name)
	ids := map[string]int{}
	for _, l := range []string{"factory", "urgent", "proofmill-review", "proofmill-done"} {
		var got struct{ ID int }
		s.must(t, "POST", "/repos/"+repo+"/labels", m{"name": l, "color": "#00ff00"}, &got)
		ids[l] = got.ID
	}
	issue := func(n int) string { return fmt.Sprintf("/repos/%s/issues/%d", repo, n) }
	label := func(n int, names ...string) {
		t.Helper()
		var list []int
		for _, l := range names {
			list = append(list, ids[l])
		}
		s.must(t, "PUT", issue(n)+"/labels", m{"labels": list}, nil)
	}
	return place{repo: repo, token: s.writer(t, repo), conn: func() m { return m{"type": "gitea", "url": s.url} }, label: label,
		issue: func(text string) int {
			var i struct{ Number int }
			s.must(t, "POST", "/repos/"+repo+"/issues", m{"title": "times.sh is wrong", "body": text, "labels": []int{ids["factory"]}}, &i)
			return i.Number
		},
		edit: func(n int, text string) { s.must(t, "PATCH", issue(n), m{"body": text}, nil) },
		open: func(n int, yes bool) {
			s.must(t, "PATCH", issue(n), m{"state": map[bool]string{true: "open", false: "closed"}[yes]}, nil)
		},
		labels: func(n int) (out []string) {
			var i struct{ Labels []struct{ Name string } }
			s.must(t, "GET", issue(n), nil, &i)
			for _, l := range i.Labels {
				out = append(out, l.Name)
			}
			return
		},
		pulls: func() (out []change) {
			for _, x := range giteaPulls(t, s, repo) {
				c := change{x.Number, x.Head.Ref, x.Body, x.State}
				if x.Merged {
					c.state = "merged"
				}
				out = append(out, c)
			}
			return
		},
		close: func(id int) {
			s.must(t, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, id), m{"state": "closed"}, nil)
		},
		merge: func(id int) {
			s.must(t, "POST", fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, id), m{"Do": "merge"}, nil)
		},
		address: func(n int) string { return fmt.Sprintf("%s/%s/issues/%d", s.url, repo, n) },
	}
}

// writer makes an account that may do no more than the guide asks for: write to this repo.
func (s *server) writer(t *testing.T, repo string) (token string) {
	t.Helper()
	name, password := "bot-"+random(), random()+"Aa1"
	s.must(t, "POST", "/admin/users", m{"username": name, "email": name + "@example.com", "password": password, "must_change_password": false}, nil)
	s.must(t, "PUT", "/repos/"+repo+"/collaborators/"+name, m{"permission": "write"}, nil)
	as := &server{api: s.api, client: s.client, auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(name+":"+password))}
	var made struct{ SHA1 string }
	as.must(t, "POST", "/users/"+name+"/tokens", m{"name": "factory", "scopes": []string{"write:repository", "write:issue", "read:user"}}, &made)
	return made.SHA1
}

// More tickets than any server returns at once.
func manyTickets(t *testing.T, p place) {
	t.Helper()
	const n = 120
	for range n {
		p.issue("one of many")
	}
	conn := p.conn()
	t.Setenv("PROOFMILL_E2E_IN", p.token)
	conn["token"] = "env:PROOFMILL_E2E_" + "IN"
	b, _ := json.Marshal(m{"version": 1, "connections": m{"in": conn},
		"routes": []any{m{"from": m{"connection": "in", "labels": []string{"factory"}}, "to": m{"connection": "in", "repos": []string{p.repo}}}}})
	file := filepath.Join(t.TempDir(), "factory.yaml")
	os.WriteFile(file, b, 0o600)
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	in, _, err := ports.One[ports.Intake](ports.Env{Config: c, Route: c.Routes[0], Data: t.TempDir()}, "intake")
	if err != nil {
		t.Fatal(err)
	}
	flow, err := in.Workflow(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, err := intake.Adapter(flow)
	if err != nil {
		t.Fatal(err)
	}
	list, err := a.FetchCandidateIssues(t.Context())
	seen := map[string]bool{}
	for _, i := range list {
		seen[i.Identifier] = true
	}
	if err != nil || len(seen) != n {
		t.Errorf("%d of %d tickets: %v", len(seen), n, err)
	}
}

func TestManyTicketsOnGitea(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	manyTickets(t, giteaPlace(t, startGitea(t), "many"))
}

func TestLifecycleOnGitea(t *testing.T) {
	short(t)
	s := startGitea(t)
	for _, name := range []string{"shop", "Web_Shop.2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lifecycle(t, giteaPlace(t, s, name))
		})
	}
}

// jobName is what the guide promises: acme-app-7, or a part of a hash when the name of the project
// cannot be a branch. It is written here again, so that a change of the names is noticed.
func jobName(repo string, n int) string {
	slug := strings.Join(strings.FieldsFunc(repo, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", r)
	}), "-")
	if strings.Replace(repo, "/", "-", 1) != slug || strings.Count(slug, "-") > 1 || len(slug) > 40 {
		slug = strings.Trim(slug[max(len(slug)-32, 0):], "-") + fmt.Sprintf("-%x", sha256.Sum256([]byte(strings.ToLower(repo))))[:9]
	}
	return fmt.Sprintf("%s-%d", slug, n)
}

// Issue 1 of two projects, on two routes that lead to one repo, and a third route for the same
// project with another label.
func TestSameNumberInTwoProjects(t *testing.T) {
	short(t)
	s := startGitea(t)
	code, a, b := giteaRepo(t, s, "code"), giteaPlace(t, s, "plans-a"), giteaPlace(t, s, "plans-b")
	for _, p := range []place{a, b} {
		if n := p.issue("3 times 4 should be 12, says " + p.repo); n != 1 {
			t.Fatal("control: the number is", n)
		}
	}
	f := planning(t, a.conn, s.token, code) // one account for three repos
	conns := f.config["connections"].(m)
	route := func(from, label string) m {
		return m{"from": m{"connection": from, "labels": []string{label}}, "to": m{"connection": "out", "repos": []string{code}}}
	}
	conns["a"], conns["b"] = m{"type": "gitea", "url": s.url, "token": conns["in"].(m)["token"], "path": a.repo}, m{"type": "gitea", "url": s.url, "token": conns["in"].(m)["token"], "path": b.repo}
	f.config["routes"] = []any{route("a", "factory"), route("b", "factory"), route("a", "urgent")}
	urgent := a.issue("3 times 4 should be 12, and it is urgent")
	a.label(urgent, "urgent")
	if out, _ := f.run(t, "run"); len(policy.Open(f.records(t))) != 3 {
		t.Fatal("not three plans:", out)
	}
	want := map[string]string{}
	for _, job := range []string{jobName(a.repo, 1), jobName(b.repo, 1), jobName(a.repo, 2)} {
		if job != jobName(a.repo, 1) {
			want["proofmill/"+job] = f.approve(t, job)
		}
	}
	out, _ := f.run(t, "run")
	got := giteaPulls(t, s, code)
	for _, p := range got {
		if scope, ok := want[p.Head.Ref]; !ok || !strings.Contains(p.Body, scope) {
			t.Errorf("%s was not approved, or not with this plan: %s", p.Head.Ref, p.Body)
		}
	}
	if n, _ := f.plans(t, ""); len(got) != 2 || n != 3 {
		t.Errorf("%d requests and %d plans: %s", len(got), n, out)
	}
	if l := a.labels(1); !slices.Contains(l, "factory") { // the control: nobody approved this one
		t.Error("the ticket that waits moved on:", l)
	}
}

func (s *server) gitlabPlace(t *testing.T, repo string, conn func() m, bot *server) place {
	t.Helper()
	id := "/projects/" + url.PathEscape(repo)
	issue := func(n int) string { return fmt.Sprintf("%s/issues/%d", id, n) }
	return place{repo: repo, token: bot.token, conn: conn,
		issue: func(text string) int {
			var i struct{ IID int }
			s.must(t, "POST", id+"/issues", m{"title": "times.sh is wrong", "description": text, "labels": "factory"}, &i)
			return i.IID
		},
		edit: func(n int, text string) { s.must(t, "PUT", issue(n), m{"description": text}, nil) },
		open: func(n int, yes bool) {
			s.must(t, "PUT", issue(n), m{"state_event": map[bool]string{true: "reopen", false: "close"}[yes]}, nil)
		},
		label: func(n int, names ...string) { s.must(t, "PUT", issue(n), m{"labels": strings.Join(names, ",")}, nil) },
		labels: func(n int) []string {
			var i struct{ Labels []string }
			s.must(t, "GET", issue(n), nil, &i)
			return i.Labels
		},
		pulls: func() (out []change) {
			var list []struct {
				IID                int
				State, Description string
				Branch             string `json:"source_branch"`
			}
			s.must(t, "GET", id+"/merge_requests?state=all&order_by=created_at&sort=asc", nil, &list)
			for _, x := range list {
				out = append(out, change{x.IID, x.Branch, x.Description, x.State})
			}
			return
		},
		close: func(n int) {
			s.must(t, "PUT", fmt.Sprintf("%s/merge_requests/%d", id, n), m{"state_event": "close"}, nil)
		},
		merge: func(n int) {
			eventually(t, "the merge", func() bool {
				return s.call(t, "PUT", fmt.Sprintf("%s/merge_requests/%d/merge", id, n), m{}, nil)/100 == 2
			})
		},
		address: func(n int) string { // GitLab 19 calls it a work item
			var i struct {
				WebURL string `json:"web_url"`
			}
			s.must(t, "GET", issue(n), nil, &i)
			return i.WebURL
		},
	}
}
