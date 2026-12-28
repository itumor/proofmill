package stub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type call struct {
	method, path, body string
	code               int
}

// Every strict answer, each next to a call that differs in that one point and is accepted.
func TestTrackerStrictAnswers(t *testing.T) {
	jira := func(cloud bool, context ...string) func(t *testing.T) *Tracker {
		return func(t *testing.T) *Tracker {
			s := NewJira(t, cloud, context...)
			s.Items = []*Item{{Key: "KAN-1", Title: "t", Author: "ann", Status: "To Do"}}
			return s
		}
	}
	with := func(change func(*Tracker)) func(t *testing.T) *Tracker {
		return func(t *testing.T) *Tracker {
			s := jira(false)(t)
			change(s)
			return s
		}
	}
	linear := func(t *testing.T) *Tracker {
		s := NewLinear(t)
		s.Items = []*Item{{Key: "ENG-1", Title: "t", Author: "ann", Status: "Todo"}}
		return s
	}
	search := func(api, jql, more string) string {
		return api + "?jql=" + url.QueryEscape(jql) + more
	}
	const dc, cloud = "/rest/api/2", "/rest/api/3"
	document := `{"body":{"type":"doc","version":1,"content":[]}}`
	get := func(path string, code int) call { return call{"GET", path, "", code} }
	post := func(path, body string, code int) call { return call{"POST", path, body, code} }
	put := func(body string, code int) call { return call{"PUT", dc + "/issue/KAN-1", body, code} }

	const byNumbers = `query IssueStatesByNumbers($teamKey: String!, $numbers: [Float!]!, $first: Int!) {
  issues(filter: { team: { key: { eq: $teamKey } }, number: { in: $numbers } }, first: $first) {
    nodes { identifier number state { name } }
  }
}`
	const update = `mutation IssueUpdateState($id: String!, $stateId: String!) {
  issueUpdate(id: $id, input: { stateId: $stateId }) {
    success
    issue { id state { name } }
  }
}`
	graph := func(query, variables string, code int) call {
		b, _ := json.Marshal(map[string]any{"query": query, "variables": json.RawMessage(variables)})
		return call{"POST", "", string(b), code}
	}
	numbers := `{"teamKey":"ENG","numbers":[1],"first":1}`

	for name, c := range map[string]struct {
		server          func(t *testing.T) *Tracker
		refused, accept call
	}{
		"text as a Cloud comment":    {jira(true), post(cloud+"/issue/KAN-1/comment", `{"body":"hi"}`, 400), post(cloud+"/issue/KAN-1/comment", document, 201)},
		"document as a DC comment":   {jira(false), post(dc+"/issue/KAN-1/comment", document, 400), post(dc+"/issue/KAN-1/comment", `{"body":"hi"}`, 201)},
		"unknown project":            {jira(false), get(search(dc+"/search", `project = "NO"`, ""), 400), get(search(dc+"/search", `project = "KAN"`, ""), 200)},
		"order inside the parens":    {jira(false), get(search(dc+"/search", `(project = "KAN" ORDER BY x) AND project = "KAN"`, ""), 400), get(search(dc+"/search", `(project = "KAN") ORDER BY created ASC`, ""), 200)},
		"unknown order":              {jira(false), get(search(dc+"/search", `project = "KAN" ORDER BY rank`, ""), 400), get(search(dc+"/search", `project = "KAN" ORDER BY key ASC`, ""), 200)},
		"unknown key":                {jira(false), get(search(dc+"/search", `key IN ("KAN-9")`, ""), 400), get(search(dc+"/search", `key IN ("KAN-9")`, "&validateQuery=false"), 200)},
		"unknown id on Cloud":        {jira(true), get(search(cloud+"/search/jql", `id IN (99)`, "&validateQuery=false"), 400), get(search(cloud+"/search/jql", `id IN (10001)`, ""), 200)},
		"transition not from here":   {with(func(s *Tracker) { s.Transitions = map[string][]string{"To Do": {"In Review"}} }), post(dc+"/issue/KAN-1/transitions", `{"transition":{"id":"13"}}`, 400), post(dc+"/issue/KAN-1/transitions", `{"transition":{"id":"12"}}`, 204)},
		"required field":             {with(func(s *Tracker) { s.Required = []string{"resolution"} }), post(dc+"/issue/KAN-1/transitions", `{"transition":{"id":"13"}}`, 400), post(dc+"/issue/KAN-1/transitions", `{"transition":{"id":"13"},"fields":{"resolution":{"name":"Done"}}}`, 204)},
		"label with a space":         {jira(false), put(`{"update":{"labels":[{"add":"a b"}]}}`, 400), put(`{"update":{"labels":[{"add":"a-b"}]}}`, 204)},
		"replacing the fields":       {jira(false), put(`{"fields":{"labels":["a"]}}`, 400), put(`{"update":{"labels":[{"remove":"a"}]}}`, 204)},
		"unknown comment order":      {jira(false), get(dc+"/issue/KAN-1/comment?orderBy=updated", 400), get(dc+"/issue/KAN-1/comment?orderBy=-created", 200)},
		"outside the context path":   {jira(false, "/jira"), get("!"+dc+"/issue/KAN-1", 404), get(dc+"/issue/KAN-1", 200)},
		"changed query":              {linear, graph(strings.Replace(byNumbers, "number state", "nope state", 1), numbers, 200), graph(byNumbers, numbers, 200)},
		"missing variable":           {linear, graph(byNumbers, `{"teamKey":"ENG","first":1}`, 200), graph(byNumbers, numbers, 200)},
		"variable of the wrong type": {linear, graph(byNumbers, `{"teamKey":"ENG","numbers":["1"],"first":1}`, 200), graph(byNumbers, numbers, 200)},
		"unknown issue":              {linear, graph(update, `{"id":"uuid-ENG-9","stateId":"state-Done"}`, 200), graph(update, `{"id":"uuid-ENG-1","stateId":"state-Done"}`, 200)},
		"unknown state":              {linear, graph(update, `{"id":"uuid-ENG-1","stateId":"state-Nope"}`, 200), graph(update, `{"id":"uuid-ENG-1","stateId":"state-Done"}`, 200)},
		"rate limit":                 {func(t *testing.T) *Tracker { s := linear(t); s.Limited = 1; return s }, graph(byNumbers, numbers, 429), graph(byNumbers, numbers, 200)},
	} {
		t.Run(name, func(t *testing.T) {
			s := c.server(t)
			for k, q := range []call{c.refused, c.accept} {
				address := s.URL + q.path
				if outside, ok := strings.CutPrefix(q.path, "!"); ok {
					address = s.Server.Listener.Addr().String()
					address = "http://" + address + outside
				}
				r, err := http.NewRequestWithContext(t.Context(), q.method, address, strings.NewReader(q.body))
				if err != nil {
					t.Fatal(err)
				}
				switch user, pass, ok := strings.Cut(s.Token, ":"); {
				case ok:
					r.Header.Set("Authorization", Basic(user, pass))
				case q.path == "": // Linear
					r.Header.Set("Authorization", s.Token)
				default:
					r.Header.Set("Authorization", "Bearer "+s.Token)
				}
				res, err := http.DefaultClient.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(res.Body)
				res.Body.Close()
				// Linear answers most refusals with 200 and a list of errors.
				refused := res.StatusCode >= 400 || strings.HasPrefix(string(b), `{"errors":`)
				if res.StatusCode != q.code || refused != (k == 0) {
					t.Errorf("%s %s: %d %s", q.method, q.path, res.StatusCode, b)
				}
			}
		})
	}
}

// The answers that differ in their content, not in their status.
func TestTrackerStrictContent(t *testing.T) {
	s := NewJira(t, true)
	s.Stale = true
	s.Items = []*Item{{Key: "KAN-1", Author: "ann", Status: "To Do", Editors: make([]string, 120)}, {Key: "KAN-2", Body: "a\nb\n", SoftBreaks: true}}
	read := func(method, path, body string) string {
		r, _ := http.NewRequestWithContext(t.Context(), method, s.URL+"/rest/api/3"+path, strings.NewReader(body))
		user, pass, _ := strings.Cut(s.Token, ":")
		r.Header.Set("Authorization", Basic(user, pass))
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	has := func(path, want string, present bool) {
		if got := read("GET", path, ""); strings.Contains(got, want) != present {
			t.Errorf("%s: %q present %v: %s", path, want, !present, got)
		}
	}
	has("/search/jql?jql=id+IN+(10001)", `"key"`, false)
	has("/search/jql?jql=id+IN+(10001)&fields=status", `"KAN-1"`, true)
	has("/search/jql?jql=id+IN+(10001)&fields=status", `"summary"`, false)
	has("/issue/KAN-1", `"description":null`, true)
	has("/issue/KAN-2", `"hardBreak"`, true)
	has("/issue/KAN-1?expand=changelog", `"maxResults":100`, true)
	has("/issue/KAN-1?expand=changelog", `"total":100`, true)

	const search = "/search/jql?jql=id+IN+(10001)&fields=status"
	move := func(id string) { read("POST", "/issue/KAN-1/transitions", `{"transition":{"id":"`+id+`"}}`) }
	move("12")
	has(search, "To Do", true)
	has(search, "In Review", true)
	move("13")
	has(search+"&reconcileIssues=10001", "Done", true)
}
