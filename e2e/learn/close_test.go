package learn

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

type issue struct {
	State  string
	Labels []struct{ Name string }
}

// ticketIs compares issue 1 of a repo: open or closed, its label, and how many comments of ours it has.
func (s *server) ticketIs(t *testing.T, repo, state, label string, comments int) []string {
	t.Helper()
	var i issue
	var all []struct{ Body string }
	if a, b := s.api(t, "GET", "/repos/"+repo+"/issues/1", nil, &i), s.api(t, "GET", "/repos/"+repo+"/issues/1/comments", nil, &all); a != 200 || b != 200 {
		t.Fatal("issue:", a, b)
	}
	var labels, texts []string
	for _, l := range i.Labels {
		labels = append(labels, l.Name)
	}
	for _, c := range all {
		if strings.Contains(c.Body, "every request for this ticket is merged") || strings.Contains(c.Body, "was taken back") {
			texts = append(texts, c.Body)
		}
	}
	if i.State != state || !slices.Equal(labels, []string{label}) || len(texts) != comments {
		t.Errorf("the ticket is %s with %v and %q; want %s with %s and %d comments", i.State, labels, texts, state, label, comments)
	}
	return texts
}

// followed lists what the looks recorded: the state of a request, or what happened to the ticket.
func (j *job) followed(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(j.dir + "/data/audit.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r struct {
			Action string
			Detail struct {
				State    string
				MergedBy string `json:"merged_by"`
			}
		}
		if json.Unmarshal([]byte(l), &r) != nil {
			continue // a detail of another shape
		}
		if r.Action == "request.state" {
			out = append(out, strings.TrimSpace(r.Detail.State+" "+r.Detail.MergedBy))
		} else if strings.HasPrefix(r.Action, "ticket.") {
			out = append(out, r.Action)
		}
	}
	// Gitea finds out after a moment whether a request can be merged. A look before that is one record more
	// of the same state.
	return strings.Join(slices.Compact(out), ", ")
}

func (j *job) follows(t *testing.T, want string) {
	t.Helper()
	if got := j.followed(t); got != want {
		t.Errorf("recorded %q, want %q", got, want)
	}
}

// ticket -> request -> a person merges -> the issue is closed, once. Then the change is taken back.
func TestAMergeClosesTheIssue(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	repo := s.repo(t, "close", app)
	j := newJob(t, []string{repo}, ticket, fix, "", "")
	numbered(t, j, repo, planInIssue)
	key := j.name(t)
	p := s.pulls(t, repo)
	if len(p) != 1 {
		t.Fatalf("%+v", p)
	}
	j.must(t, "run")
	j.follows(t, "open")
	s.ticketIs(t, repo, "open", "proofmill-review", 0)

	s.merge(t, repo, p[0], "merge")
	j.must(t, "run")
	if c := s.ticketIs(t, repo, "closed", "proofmill-done", 1); len(c) != 1 || !strings.Contains(c[0], p[0].URL) {
		t.Error(c)
	}
	j.follows(t, "open, merged factory, ticket.closed")
	j.must(t, "run")
	s.ticketIs(t, repo, "closed", "proofmill-done", 1)
	j.follows(t, "open, merged factory, ticket.closed")

	j.must(t, "undo", key)
	j.must(t, "run")
	s.ticketIs(t, repo, "closed", "proofmill-done", 1) // a draft changes nothing
	p = s.pulls(t, repo)
	if len(p) != 2 {
		t.Fatalf("%+v", p)
	}
	s.merge(t, repo, p[1], "merge")
	j.must(t, "run")
	j.must(t, "run")
	s.ticketIs(t, repo, "open", "proofmill-review", 2)
	j.follows(t, "open, merged factory, ticket.closed, open, merged factory, ticket.opened")
	if n := len(s.pulls(t, repo)); n != 2 {
		t.Errorf("the open ticket started another job: %d requests", n)
	}
}

// One of two repos is merged, so the work is not done.
func TestHalfAMergeLeavesTheIssueOpen(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	first, second := s.repo(t, "half-a", app), s.repo(t, "half-b", app)
	j := newJob(t, []string{first, second}, ticket, fix, "", "  plan: { on: true, provider: 'exec:./plan.sh' }\n")
	write(t, j.dir+"/plan.sh", twoRepos(first, second))
	numbered(t, j, first, "3 times 4 should be 12.")
	j.must(t, "run")
	a, b := s.pulls(t, first), s.pulls(t, second)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("%d and %d requests", len(a), len(b))
	}
	s.merge(t, first, a[0], "merge")
	j.must(t, "run")
	s.ticketIs(t, first, "open", "proofmill-review", 0)
	s.merge(t, second, b[0], "merge")
	j.must(t, "run")
	if c := s.ticketIs(t, first, "closed", "proofmill-done", 1); len(c) != 1 || !strings.Contains(c[0], a[0].URL) || !strings.Contains(c[0], b[0].URL) {
		t.Error("control: both are merged:", c)
	}
}

// A request that was closed without a merge, and a route that says no.
func TestTheIssueStaysOpen(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	refused, off := s.repo(t, "refused", app), s.repo(t, "off", app)
	for _, repo := range []string{refused, off} {
		j := newJob(t, []string{repo}, ticket, fix, "", "")
		numbered(t, j, repo, planInIssue)
		if repo == off {
			c := readFile(t, j.dir+"/factory.yaml")
			write(t, j.dir+"/factory.yaml", strings.Replace(c, "    engine:", "    close_ticket: false\n    engine:", 1))
		}
		j.must(t, "run")
		p := s.pulls(t, repo)
		if len(p) != 1 {
			t.Fatalf("%+v", p)
		}
		want := "open, merged factory"
		if repo == off {
			s.merge(t, repo, p[0], "merge")
		} else {
			want = "open, closed"
			if c := s.api(t, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, p[0].Number), map[string]string{"state": "closed"}, nil); c != 201 {
				t.Fatal("close:", c)
			}
		}
		j.must(t, "run")
		j.must(t, "run")
		s.ticketIs(t, repo, "open", "proofmill-review", 0)
		j.follows(t, want)
	}
}
