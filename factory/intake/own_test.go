package intake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// ownForge is a tracker that keeps its tickets.
type ownForge struct {
	typ     string
	issues  []map[string]any
	posts   []map[string]any
	reads   int
	down    bool // it cannot be read
	cut     bool // it keeps a new ticket and answers with an error
	refuses bool
}

func (f *ownForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
	place := map[string]string{"github": "/api/v3/repos/acme/factory/", "gitlab": "/api/v4/projects/acme%2Ffactory/", "gitea": "/api/v1/repos/acme/factory/"}[f.typ]
	q := r.URL.Query()
	switch call := r.Method + " " + strings.TrimPrefix(r.URL.EscapedPath(), place); {
	case call == "GET issues":
		f.reads++
		list := []map[string]any{}
		for _, x := range f.issues {
			if q.Get("page") == "1" && (q.Get("state") == "all" || x["state"] == q.Get("state")) {
				list = append(list, x)
			}
		}
		if f.down {
			reply(403, nil)
			return
		}
		reply(200, list)
	case call == "GET labels" && q.Get("page") == "1":
		reply(200, []any{map[string]any{"id": 4, "name": "factory"}, map[string]any{"id": 5, "name": "self"}})
	case call == "GET labels":
		reply(200, []any{})
	case call == "POST issues":
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		f.posts = append(f.posts, in)
		if f.refuses {
			reply(403, nil)
			return
		}
		x := f.issue(len(f.issues)+1, fmt.Sprint(in["body"]))
		if f.typ == "gitlab" {
			x["description"] = in["description"]
			delete(x, "body")
		}
		switch in["labels"].(type) {
		case string:
			x["labels"] = strings.Split(in["labels"].(string), ",")
		case []any:
			x["labels"] = []any{map[string]any{"name": "factory"}, map[string]any{"name": "self"}}
		}
		f.issues = append(f.issues, x)
		if f.cut {
			reply(500, nil)
			return
		}
		reply(201, x)
	default:
		reply(404, nil)
	}
}

func (f *ownForge) issue(n int, body string) map[string]any {
	if f.typ == "gitlab" {
		return map[string]any{"id": 900 + n, "iid": n, "web_url": fmt.Sprintf("https://x/%d", n), "state": "opened", "description": body}
	}
	return map[string]any{"id": 900 + n, "number": n, "html_url": fmt.Sprintf("https://x/%d", n), "state": "open", "body": body, "pull_request": nil}
}

type own struct {
	*testing.T
	f   *ownForge
	c   *config.Config
	log *audit.Log
}

func newOwn(t *testing.T, typ string, entry map[string]any) *own {
	f := &ownForge{typ: typ}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	t.Setenv("PROOFMILL_TEST_OWN", "fake")
	r := config.Route{Name: "Shop"}
	r.From.Connection, r.From.Labels, r.To.Connection, r.To.Repos = "c", []string{"factory", "self"}, "c", []string{"acme/shop"}
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return &own{t, f, &config.Config{Routes: []config.Route{r},
		Connections: map[string]config.Connection{"c": {Type: typ, URL: s.URL, Path: "acme/shop", Token: "env:PROOFMILL_TEST_OWN"}},
		Features:    map[string]config.Feature{"detect": {On: true, Settings: map[string]any{"own_problems": map[string]any{"Shop": entry}}}}}, log}
}

// stops writes a job that stopped for this reason.
func (o *own) stops(reason string, jobs ...string) {
	o.Helper()
	for _, job := range jobs {
		for _, r := range []struct {
			action string
			detail any
		}{
			{"gate.start", map[string]bool{"allow": true}},
			{"plan", map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "acme/shop"}}}, "ticket": map[string]string{"title": "FOREIGN title", "body": "FOREIGN body"}}},
			{"job.failed", map[string]any{"result": map[string]string{"reason": reason}}},
		} {
			if _, err := o.log.Append("a", r.action, job, r.detail); err != nil {
				o.Fatal(err)
			}
		}
	}
}

// writes calls it so many days from now.
func (o *own) writes(days int) (string, error) {
	o.Helper()
	said, err := WriteOwn(o.Context(), o.c, o.log, "a", time.Now().Add(time.Duration(days)*24*time.Hour))
	return strings.Join(said, "\n"), err
}

func (o *own) wants(days, posts int, says string) {
	o.Helper()
	if said, err := o.writes(days); err != nil || !strings.Contains(said, says) || len(o.f.posts) != posts {
		o.Fatalf("%q, %v, %d tickets, wanted %d and %q", said, err, len(o.f.posts), posts, says)
	}
}

var entry = map[string]any{"repo": "acme/factory"}

const refusedLine = "dial tcp: connection refused"

func TestOwnTicketForThreeJobs(t *testing.T) {
	for _, typ := range []string{"github", "gitlab", "gitea"} {
		o := newOwn(t, typ, entry)
		o.stops(refusedLine, "acme-shop-1", "acme-shop-2")
		o.wants(0, 0, "no ticket for project Shop")
		o.stops(refusedLine, "acme-shop-2") // the same job again
		o.wants(0, 0, "no ticket for project Shop")
		o.stops(refusedLine, "acme-shop-3")
		o.wants(0, 1, "https://x/1")
		text := fmt.Sprint(o.f.posts[0]["body"], o.f.posts[0]["description"])
		for _, want := range []string{"comes back: server.", "3 different jobs", "- acme-shop-1: Approval\n", "- acme-shop-2: Approval\n", "- acme-shop-3: Approval\n"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: no %q in %s", typ, want, text)
			}
		}
		recs, _ := o.log.Records()
		var actions []string
		for _, r := range recs[len(recs)-2:] {
			actions = append(actions, r.Action)
		}
		var d ownRecord
		json.Unmarshal(recs[len(recs)-1].Detail, &d)
		if !slices.Equal(actions, []string{ownBegins, ownTicket}) || d.Cause != "server" || d.Key != "acme-factory-1" || d.URL != "https://x/1" {
			t.Errorf("%s: %v, %+v", typ, actions, d)
		}
	}
	// A project without an entry gets none, and an entry without a project is a mistake.
	o := newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.c.Features["detect"] = config.Feature{On: true}
	o.wants(0, 0, "no project has a repo")
	o.c.Features["detect"] = config.Feature{On: true, Settings: map[string]any{"own_problems": map[string]any{"Shp": entry}}}
	if _, err := o.writes(0); err == nil || !strings.Contains(err.Error(), "Shp") || o.f.reads+len(o.f.posts) > 0 {
		t.Error(err)
	}
}

func TestOwnTicketOnceWhileOpen(t *testing.T) {
	for _, typ := range []string{"github", "gitlab", "gitea"} {
		o := newOwn(t, typ, entry)
		o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
		o.wants(0, 1, "https://x/1")
		o.wants(2, 1, "no ticket for project Shop") // the ticket told these three already
		o.stops(refusedLine, "acme-shop-4", "acme-shop-5", "acme-shop-6")
		o.wants(2, 1, "still open: https://x/1")
		body := map[string]string{"gitlab": "description"}[typ]
		if body == "" {
			body = "body"
		}
		text := o.f.issues[0][body]
		o.f.issues[0][body] = "somebody wrote another text" // the record still knows it
		o.wants(2, 1, "still open: https://x/1")
		o.f.issues[0][body] = text
		o.f.down = true
		if _, err := o.writes(2); err == nil || len(o.f.posts) != 1 {
			t.Errorf("%s: a tracker that cannot be read: %v, %d tickets", typ, err, len(o.f.posts))
		}
		o.f.down = false
		o.f.issues[0]["state"] = "closed"
		o.wants(2, 2, "https://x/2")
	}
	// After it is closed, the jobs that it told do not make a second one.
	o := newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.wants(0, 1, "https://x/1")
	o.f.issues[0]["state"] = "closed"
	o.wants(2, 1, "no ticket for project Shop")
	o.stops(refusedLine, "acme-shop-4", "acme-shop-5")
	o.wants(2, 1, "no ticket for project Shop")
	o.stops(refusedLine, "acme-shop-6")
	o.wants(2, 2, "https://x/2")
	// Without a record the first line is enough.
	o = newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.f.issues = []map[string]any{o.f.issue(7, ownLine("server")+"\r\n\r\nmore")}
	o.wants(0, 0, "still open: https://x/7")
}

func TestOwnTicketOncePerDay(t *testing.T) {
	o := newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.stops("OOMKilled", "acme-shop-4", "acme-shop-5", "acme-shop-6")
	o.wants(0, 1, "https://x/1")
	o.wants(0, 1, "at most one a day")
	o.wants(2, 2, "https://x/2") // the other cause
	if o.f.posts[0]["title"] == o.f.posts[1]["title"] {
		t.Error(o.f.posts)
	}

	// The tracker made the ticket, and the answer got lost.
	o = newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.f.cut = true
	if said, err := o.writes(0); err == nil || said != "" || len(o.f.posts) != 1 {
		t.Fatal(said, err)
	}
	o.f.cut = false
	o.wants(0, 1, "at most one a day")
	o.wants(2, 1, "no ticket for project Shop") // found again, and it told these three
	recs, _ := o.log.Records()
	if tickets, _, loose := ownRecords(recs); len(tickets) != 1 || tickets[0].Key != "acme-factory-1" || len(loose) != 0 {
		t.Errorf("%+v, %+v", tickets, loose)
	}

	// The call died before the tracker was asked.
	o = newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	if _, err := o.log.Append("a", ownBegins, "", ownRecord{Cause: "server", Project: "Shop", Repo: "acme/factory"}); err != nil {
		t.Fatal(err)
	}
	o.wants(0, 0, "at most one a day")
	o.wants(2, 1, "https://x/1")

	// A refusal uses up the day too.
	o = newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.f.refuses = true
	if _, err := o.writes(0); err == nil {
		t.Error("a refusal is no error")
	}
	o.wants(0, 1, "at most one a day")
}

func TestOwnTicketJobDoesNotCount(t *testing.T) {
	o := newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.wants(0, 1, "https://x/1")
	o.f.issues[0]["state"] = "closed"
	o.stops("OOMKilled", "acme-shop-4", "acme-shop-5", "acme-factory-1")
	o.wants(2, 1, "no ticket for project Shop")

	// Its key is found also when the answer to the call got lost and the ticket is closed by now.
	o = newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.f.cut = true
	o.writes(0)
	o.f.cut = false
	o.f.issues[0]["state"] = "closed"
	o.stops("OOMKilled", "acme-shop-4", "acme-shop-5", "acme-factory-1")
	o.wants(2, 1, "no ticket for project Shop")
	// Control: the same three jobs count when none of them is for such a ticket.
	o = newOwn(t, "github", entry)
	o.stops("OOMKilled", "acme-shop-4", "acme-shop-5", "acme-factory-1")
	o.wants(0, 1, "https://x/1")
}

func TestOwnTicketHoldsNoForeignText(t *testing.T) {
	for _, reason := range []string{
		`refused: check "FOREIGN check" failed with exit code 1: FOREIGN log`,
		`refused: check "plan of acme/FOREIGN: FOREIGN check" failed with exit code 1: FOREIGN log`,
		`refused: check "plan of acme/FOREIGN: FOREIGN check" failed with exit code 137`,
		"dial tcp FOREIGN: connection refused",
	} {
		o := newOwn(t, "github", entry)
		o.stops(reason, "acme-shop-1", "acme-shop-2", "acme-shop-3", "FOREIGN name of a job")
		o.wants(0, 1, "https://x/1")
		recs, _ := o.log.Records()
		all := fmt.Sprint(o.f.posts[0], string(recs[len(recs)-2].Detail), string(recs[len(recs)-1].Detail))
		if strings.Contains(all, "FOREIGN") || strings.Contains(all, "`") {
			t.Errorf("%s: %s", reason, all)
		}
		if p, err := planInText(fmt.Sprint(o.f.posts[0]["body"])); p != nil || err != nil {
			t.Error("it holds a plan")
		}
	}
}

func TestOwnTicketLabelOnlyWhenAllowed(t *testing.T) {
	for _, typ := range []string{"github", "gitlab", "gitea"} {
		for _, label := range []any{nil, false, true} {
			e := map[string]any{"repo": "acme/factory"}
			if label != nil {
				e["label"] = label
			}
			o := newOwn(t, typ, e)
			o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
			o.wants(0, 1, "https://x/1")
			got, set := o.f.posts[0]["labels"]
			if want := map[string]string{"github": "[factory self]", "gitlab": "factory,self", "gitea": "[4 5]"}[typ]; set != (label == true) || set && fmt.Sprint(got) != want {
				t.Errorf("%s with label %v: %v", typ, label, got)
			}
		}
	}
	// The project that reads this repo knows which labels start work there.
	o := newOwn(t, "github", map[string]any{"repo": "acme/factory", "label": true})
	r := config.Route{Name: "Factory"}
	r.From.Connection, r.From.Path, r.From.Labels, r.To.Connection, r.To.Repos = "c", "acme/factory", []string{"self"}, "c", []string{"acme/factory"}
	o.c.Routes = append(o.c.Routes, r)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	o.wants(0, 1, "https://x/1")
	if got := fmt.Sprint(o.f.posts[0]["labels"]); got != "[self]" {
		t.Error(got)
	}
}

// A project whose tracker cannot be used holds no other one back.
func TestOwnTicketOfTheOtherProject(t *testing.T) {
	o := newOwn(t, "github", entry)
	o.c.Connections["jira"] = config.Connection{Type: "jira", URL: "http://127.0.0.1:1", Path: "ACME"}
	r := o.c.Routes[0]
	r.Name, r.From.Connection, r.From.Labels, r.To.Repos = "Bank", "jira", []string{"factory"}, []string{"acme/bank"}
	o.c.Routes = append(o.c.Routes, r)
	o.c.Features["detect"] = config.Feature{On: true, Settings: map[string]any{"own_problems": map[string]any{"Bank": entry, "Shop": entry}}}
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2", "acme-shop-3")
	for _, job := range []string{"acme-bank-1", "acme-bank-2", "acme-bank-3"} {
		for action, detail := range map[string]any{"plan": map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "acme/bank"}}}}} {
			o.log.Append("a", action, job, detail)
		}
		o.log.Append("a", "job.failed", job, map[string]any{"result": map[string]string{"reason": refusedLine}})
	}
	said, err := o.writes(0)
	if err == nil || !strings.Contains(err.Error(), "Bank") || len(o.f.posts) != 1 || !strings.Contains(said, "https://x/1") {
		t.Errorf("%q, %v, %d tickets", said, err, len(o.f.posts))
	}
}
