package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	_ "github.com/itumor/proofmill/internal/scm/gitea"
	_ "github.com/itumor/proofmill/internal/scm/github"
	_ "github.com/itumor/proofmill/internal/scm/gitlab"
	_ "github.com/itumor/proofmill/internal/tracker/linear"
)

// board is a tracker with one ticket, which a job has left in "review".
type board struct {
	conn     config.Connection
	token    string
	key      string // the name of the job
	url      string
	ticket   func() (status string, labels []string, closed bool)
	set      func(title, body, status string, closed bool) // what a person does; "" keeps it
	comments func() []string
	calls    func() int // writes so far
	reopen   func(at time.Time)
	fail     func(yes bool) // the tracker refuses to close
}

const (
	title = "wrong sum"
	body  = "one line\nand another"
)

func boards(t *testing.T) map[string]*board {
	labels := []string{"bug", "proofmill-review"}
	g := stub.NewGitHub(t)
	g.Commit("acme/app", "main", map[string]string{"a": "1"})
	g.Issues["acme/app"] = []stub.Issue{{Number: 7, Title: title, Body: body, Author: "ann", Labels: labels, State: "open"}}
	i := &g.Issues["acme/app"][0]
	writes := func(calls []string) (n int) {
		for _, c := range calls {
			if !strings.HasPrefix(c, "GET ") && !strings.HasSuffix(c, "/graphql") {
				n++
			}
		}
		return n
	}
	out := map[string]*board{"github": {conn: config.Connection{Type: "github", URL: g.URL, Path: "acme/app"}, token: g.Token, key: "acme-app-7", url: g.URL + "/acme/app/issues/7",
		ticket: func() (string, []string, bool) { return "", i.Labels, i.State == "closed" },
		set: func(title, body, status string, closed bool) {
			change(&i.Title, title)
			change(&i.Body, body)
			if status != "" {
				i.Labels = []string{"bug", status}
			}
			i.State = map[bool]string{true: "closed", false: "open"}[closed]
		},
		comments: func() (out []string) {
			for _, c := range g.Comments["acme/app/7"] {
				out = append(out, c["body"].(string))
			}
			return out
		},
		calls:  func() int { return writes(g.Calls) },
		reopen: func(at time.Time) { i.Reopened = append(i.Reopened, at.UTC().Format(time.RFC3339)) },
		fail: func(yes bool) {
			g.Refused = map[string]int{}
			if yes {
				g.Refused["PATCH /repos/acme/app/issues/7"] = 403
			}
		}}}
	for _, typ := range []string{"gitlab", "gitea"} {
		s := newLabelled(t, typ)
		out[typ] = &board{conn: config.Connection{Type: typ, URL: s.URL, Path: "acme/app"}, token: "tok", key: "acme-app-7", url: s.issue()["web_url"].(string),
			ticket: func() (string, []string, bool) { return "", s.labels, s.closed },
			set: func(title, body, status string, closed bool) {
				change(&s.title, title)
				change(&s.body, body)
				if status != "" {
					s.labels = []string{"bug", status}
				}
				s.closed = closed
			},
			comments: func() []string { return s.comments }, calls: func() int { return s.writes },
			reopen: func(at time.Time) { s.reopened = append(s.reopened, at) }, fail: func(yes bool) { s.refuse = yes }}
	}
	trackers := map[string]*stub.Tracker{"jira": stub.NewJira(t, false), "jira cloud": stub.NewJira(t, true), "linear": stub.NewLinear(t)}
	for name, s := range trackers {
		b := &board{conn: config.Connection{Type: "jira", Flavor: "data-center", URL: s.URL, Path: "KAN"}, token: s.Token, key: "KAN-7", url: s.URL + "/browse/KAN-7"}
		if name == "jira cloud" {
			b.conn.Flavor = "cloud"
		} else if name == "linear" {
			b.conn, b.key, b.url = config.Connection{Type: "linear", URL: s.URL, Path: "ENG"}, "ENG-7", s.URL+"/issue/ENG-7"
		}
		item := &stub.Item{Key: b.key, Title: title, Body: body, Author: "ann", Status: "In Review", Labels: []string{"factory"}}
		s.Items = []*stub.Item{item}
		b.ticket = func() (string, []string, bool) { return item.Status, item.Labels, item.Status == "Done" }
		b.set = func(title, body, status string, closed bool) {
			change(&item.Title, title)
			change(&item.Body, body)
			change(&item.Status, status)
			if closed {
				item.Status = "Done"
			}
		}
		b.comments = func() []string { return s.Comments }
		b.calls = func() (n int) {
			for _, c := range s.Calls {
				if strings.HasPrefix(c, "POST ") || strings.HasPrefix(c, "PUT ") || strings.HasPrefix(c, "mutation") {
					n++
				}
			}
			return n
		}
		if name != "linear" {
			b.reopen = func(at time.Time) { item.Moved = append(item.Moved, at.Format("2006-01-02T15:04:05.000-0700")) }
			b.fail = func(yes bool) {
				s.Transitions = map[string][]string{"In Review": {"To Do"}}
				if !yes {
					s.Transitions = nil
				}
			}
		}
		out[name] = b
	}
	return out
}

func change(to *string, text string) {
	if text != "" {
		*to = text
	}
}

func (b *board) open(t *testing.T) *tracker {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_CLOSER", b.token)
	b.conn.Token = "env:" + "PROOFMILL_TEST_CLOSER"
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": b.conn}}}
	e.Route.From.Connection, e.Route.From.Labels, e.Route.To.Repos = "c", []string{"factory"}, []string{"acme/app"}
	in, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	return in.(*tracker)
}

// ended is the ticket as the job read it.
func (b *board) ended(t *testing.T, tr *tracker) ports.Ended {
	t.Helper()
	tk, err := tr.ByKey(t.Context(), b.key)
	if err != nil || tk.Title != title || tk.URL != b.url {
		t.Fatalf("%+v %v", tk, err)
	}
	return ports.Ended{Ticket: tk, Since: time.Now().Add(time.Minute), Moved: time.Now().Add(time.Minute), Comment: "Proofmill: every request is merged, so job " + b.key + " is done.\n\nhttps://x/1"}
}

func TestCloseAndReopen(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			e := b.ended(t, tr)
			for n := range 2 { // twice changes nothing
				if kept, err := tr.Close(t.Context(), e); kept != "" || err != nil {
					t.Fatal(kept, err)
				}
				status, labels, closed := b.ticket()
				if !closed || len(b.comments()) != 1 || !strings.Contains(b.comments()[0], "https://x/1") {
					t.Errorf("call %d: %s %v, closed %v, comments %q", n+1, status, labels, closed, b.comments())
				}
				if tr.labelled() && !slices.Equal(sorted(labels), []string{"bug", "proofmill-done"}) {
					t.Errorf("call %d: labels %v", n+1, labels)
				}
			}
			before := b.calls()
			tr.Close(t.Context(), e)
			if b.calls() != before {
				t.Error("a ticket that is closed was written to")
			}

			e.Comment = "Proofmill: the change was taken back.\n\nhttps://x/2"
			for n := range 2 {
				if kept, err := tr.Reopen(t.Context(), e); kept != "" || err != nil {
					t.Fatal(kept, err)
				}
				status, labels, closed := b.ticket()
				if closed || len(b.comments()) != 2 || tr.labelled() && !slices.Equal(sorted(labels), []string{"bug", "proofmill-review"}) || !tr.labelled() && status != "In Review" {
					t.Errorf("reopen %d: %s %v, closed %v, comments %q", n+1, status, labels, closed, b.comments())
				}
			}
		})
	}
}

// A person was there. Then nothing is written, not even a comment.
func TestWhatAPersonDidStays(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	for what, c := range map[string]struct {
		do   func(*board)
		want string // "" closes
	}{
		"nothing":              {func(*board) {}, ""},
		"another title":        {func(b *board) { b.set("another", "", "", false) }, "changed the text"},
		"another text":         {func(b *board) { b.set("", "another", "", false) }, "changed the text"},
		"closed already":       {func(b *board) { b.set("", "", "", true) }, "closed the ticket already"},
		"moved back":           {func(b *board) { b.set("", "", b.word("factory", "To Do", "Todo"), false) }, "somebody moved the ticket"},
		"opened again":         {func(b *board) { b.reopen(future) }, "opened the ticket again"},
		"opened before the PR": {func(b *board) { b.reopen(past) }, ""},
	} {
		for name, b := range boards(t) {
			if b.reopen == nil && strings.HasPrefix(what, "opened") {
				continue // Linear is not asked
			}
			t.Run(name+" "+what, func(t *testing.T) {
				tr := b.open(t)
				e := b.ended(t, tr)
				c.do(b)
				before := b.calls()
				kept, err := tr.Close(t.Context(), e)
				if err != nil || !strings.Contains(kept, c.want) || (kept == "") != (c.want == "") {
					t.Fatalf("%q %v, want %q", kept, err, c.want)
				}
				if (b.calls() == before) != (c.want != "") {
					t.Error("writes:", b.calls()-before)
				}
			})
		}
	}
}

func (b *board) word(label, jira, linear string) string {
	return map[string]string{"jira": jira, "linear": linear, "": label}[map[bool]string{true: b.conn.Type}[b.conn.Type == "jira" || b.conn.Type == "linear"]]
}

// The factory moves the ticket when its job ends. When the merge was earlier, only Jira cannot tell
// that from a person.
func TestAMergeBeforeTheEndOfTheJob(t *testing.T) {
	for name, b := range boards(t) {
		if b.reopen == nil {
			continue
		}
		tr := b.open(t)
		e := b.ended(t, tr)
		e.Since = time.Now().Add(-time.Hour)
		b.reopen(time.Now().Add(-time.Minute))
		kept, err := tr.Close(t.Context(), e)
		if err != nil || (kept == "") != (b.conn.Type == "jira") {
			t.Errorf("%s: %q %v", name, kept, err)
		}
	}
}

// The factory died, or the tracker refused, between the comment and the closing.
func TestACutOffCloseGoesOn(t *testing.T) {
	for name, b := range boards(t) {
		if b.fail == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			e := b.ended(t, tr)
			b.fail(true)
			if kept, err := tr.Close(t.Context(), e); kept != "" || err == nil {
				t.Fatal("a refusal was not told:", kept, err)
			}
			if _, _, closed := b.ticket(); closed || len(b.comments()) != 1 {
				t.Fatal(closed, b.comments())
			}
			b.fail(false)
			if kept, err := tr.Close(t.Context(), e); kept != "" || err != nil {
				t.Fatal(kept, err)
			}
			if _, _, closed := b.ticket(); !closed || len(b.comments()) != 1 {
				t.Error(closed, b.comments())
			}
		})
	}
}

// The number is the same, and the ticket is another one.
func TestOnlyTheTicketOfTheJob(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			good := b.ended(t, tr)
			for what, tk := range map[string]contract.Ticket{
				"another server":  {Key: b.key, Title: title, Body: body, URL: "https://elsewhere.example.com/7"},
				"another project": {Key: "other-app-7", Title: title, Body: body, URL: b.url},
				"no key":          {Title: title, Body: body, URL: b.url},
			} {
				e := good
				e.Ticket = tk
				for _, call := range []func() (string, error){func() (string, error) { return tr.Close(t.Context(), e) }, func() (string, error) { return tr.Reopen(t.Context(), e) }} {
					if kept, err := call(); !errors.Is(err, ports.ErrOtherTicket) || kept != "" {
						t.Errorf("%s: %q %v", what, kept, err)
					}
				}
			}
			if _, _, closed := b.ticket(); closed || len(b.comments()) != 0 {
				t.Error("the ticket was touched")
			}
		})
	}
}

// A person who opened the ticket after we closed it has decided already.
func TestReopenLeavesAnOpenTicket(t *testing.T) {
	for name, b := range boards(t) {
		tr := b.open(t)
		e := b.ended(t, tr)
		if kept, err := tr.Reopen(t.Context(), e); err != nil || kept != "the ticket is not closed any more" || len(b.comments()) != 0 {
			t.Errorf("%s: %q %v %q", name, kept, err, b.comments())
		}
	}
}

// doctor names a status that Jira does not have. The label trackers need none.
func TestClosable(t *testing.T) {
	for name, b := range boards(t) {
		tr := b.open(t)
		if err := tr.Closable(t.Context()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if tr.conn.Type != "jira" {
			continue
		}
		tr.status["done"] = "Finished"
		if err := tr.Closable(t.Context()); err == nil || !strings.Contains(err.Error(), `no status "Finished", only To Do, In Review, Done`) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func sorted(labels []string) []string {
	out := slices.Clone(labels)
	slices.Sort(out)
	return out
}

// labelled is a GitLab or a Gitea with one issue, as far as closing needs it. Shapes:
// https://docs.gitlab.com/api/issues/, /api/notes/, /api/resource_state_events/ and the API page of a
// Gitea server. The tests in e2e use a real Gitea.
type labelledServer struct {
	*httptest.Server
	typ         string
	mu          sync.Mutex
	title, body string
	labels      []string
	closed      bool
	comments    []string
	reopened    []time.Time
	writes      int
	refuse      bool
}

var names = []string{"factory", "bug", "proofmill-review", "proofmill-done"}

func newLabelled(t *testing.T, typ string) *labelledServer {
	s := &labelledServer{typ: typ, title: title, body: body, labels: []string{"bug", "proofmill-review"}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *labelledServer) issue() map[string]any {
	state := map[bool]string{true: "closed", false: map[string]string{"gitlab": "opened", "gitea": "open"}[s.typ]}[s.closed]
	out := map[string]any{"id": 70, "iid": 7, "number": 7, "title": s.title, "description": s.body, "body": s.body, "state": state, "issue_type": "issue",
		"web_url": s.URL + "/acme/app/issues/7", "html_url": s.URL + "/acme/app/issues/7", "author": map[string]any{"username": "ann"}, "user": map[string]any{"login": "ann"},
		"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z", "labels": s.labels}
	if s.typ == "gitea" {
		out["labels"] = s.catalog(s.labels)
	}
	return out
}

func (s *labelledServer) catalog(of []string) []any {
	out := []any{}
	for n, name := range names {
		if slices.Contains(of, name) {
			out = append(out, map[string]any{"id": n + 1, "name": name})
		}
	}
	return out
}

func (s *labelledServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.EscapedPath()
	for _, front := range []string{"/api/v4/projects/acme%2Fapp", "/api/v1/repos/acme/app"} {
		path = strings.TrimPrefix(path, front)
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	send := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if r.Method != "GET" {
		s.writes++
	}
	add := func(name string) {
		if !slices.Contains(s.labels, name) {
			s.labels = append(slices.Clone(s.labels), name)
		}
	}
	remove := func(name string) {
		s.labels = slices.DeleteFunc(slices.Clone(s.labels), func(l string) bool { return l == name })
	}
	first := r.URL.Query().Get("page") < "2"
	switch route := r.Method + " " + path; route {
	case "GET /user", "GET /api/v1/user", "GET /api/v4/user":
		send(200, map[string]any{"id": 9, "login": "factory", "username": "factory"})
	case "GET ":
		send(200, map[string]any{"id": 1, "path_with_namespace": "acme/app", "full_name": "acme/app"})
	case "GET /labels":
		if !first {
			send(200, []any{})
			return
		}
		send(200, s.catalog(names))
	case "GET /issues/7":
		send(200, s.issue())
	case "GET /issues/7/notes", "GET /issues/7/comments":
		out := []any{}
		for n, c := range s.comments {
			out = append(out, map[string]any{"id": n + 1, "body": c, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z", "author": map[string]any{"username": "factory"}, "user": map[string]any{"login": "factory"}})
		}
		if !first {
			out = nil
		}
		send(200, out)
	case "POST /issues/7/notes", "POST /issues/7/comments":
		s.comments = append(s.comments, fmt.Sprint(in["body"]))
		send(201, map[string]any{"id": len(s.comments), "body": in["body"]})
	case "GET /issues/7/labels":
		if !first {
			send(200, []any{})
			return
		}
		send(200, s.catalog(s.labels))
	case "GET /issues/7/dependencies":
		send(200, []any{})
	case "GET /issues/7/resource_state_events", "GET /issues/7/timeline":
		out := []any{}
		for _, at := range s.reopened {
			out = append(out, map[string]any{"state": "reopened", "type": "reopen", "created_at": at.UTC().Format(time.RFC3339)})
		}
		send(200, out)
	case "PUT /issues/7", "PATCH /issues/7":
		event := fmt.Sprint(in["state_event"], in["state"])
		if s.refuse && strings.Contains(event, "close") {
			send(403, map[string]any{"message": "403 Forbidden"})
			return
		}
		for _, l := range words(in["add_labels"]) {
			add(l)
		}
		for _, l := range words(in["remove_labels"]) {
			remove(l)
		}
		if strings.Contains(event, "close") {
			s.closed = true
		} else if strings.Contains(event, "open") {
			s.closed = false
		}
		send(map[string]int{"PUT": 200, "PATCH": 201}[r.Method], s.issue())
	case "POST /issues/7/labels":
		for _, v := range in["labels"].([]any) {
			if n, ok := v.(float64); ok {
				add(names[int(n)-1])
			} else {
				add(v.(string))
			}
		}
		send(200, s.catalog(s.labels))
	default:
		if n, ok := strings.CutPrefix(route, "DELETE /issues/7/labels/"); ok {
			k, _ := strconv.Atoi(n)
			remove(names[k-1])
			w.WriteHeader(204)
			return
		}
		http.Error(w, `{"message":"no route `+route+`"}`, 404)
	}
}

func words(v any) (out []string) {
	switch v := v.(type) {
	case string:
		return strings.Split(v, ",")
	case []any:
		for _, x := range v {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

func TestClosed(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			e := b.ended(t, tr)
			w, before := ports.Watcher(tr), b.calls()
			if closed, err := w.Closed(t.Context(), e.Ticket); closed || err != nil {
				t.Fatal("an open ticket:", closed, err)
			}
			b.set("", "", "", true)
			if closed, err := w.Closed(t.Context(), e.Ticket); !closed || err != nil {
				t.Error("a closed ticket:", closed, err)
			}
			if b.calls() != before {
				t.Error("the question changed something")
			}
			e.Ticket.URL = "https://elsewhere.example.com/7"
			if closed, err := w.Closed(t.Context(), e.Ticket); closed || !errors.Is(err, ports.ErrOtherTicket) {
				t.Error("the ticket of another server:", closed, err)
			}
		})
	}
}
