package stub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Item is one ticket of a stub tracker.
type Item struct {
	Key, Title, Body, Author, Status string
	Labels                           []string
	Editors                          []string // people who changed the description
}

// Tracker is a Jira or Linear with one project.
type Tracker struct {
	*httptest.Server
	Token    string
	Statuses []string

	mu       sync.Mutex
	Items    []*Item
	Comments []string
	Page     int // largest page the server gives, whatever the client asks for
	Calls    []string
	Limited  int      // this many calls get 429
	Bad      []string // calls that the documented API would refuse
}

func (s *Tracker) Status(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, i := range s.Items {
		if i.Key == key {
			return i.Status
		}
	}
	return ""
}

func (s *Tracker) bad(w http.ResponseWriter, code int, text string) {
	s.Bad = append(s.Bad, text)
	reply(w, code, map[string]any{"errorMessages": []string{text}, "errors": map[string]string{}})
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

func id(n int) string { return strconv.Itoa(10001 + n) }

// NewJira is a Jira Data Center, or a Jira Cloud when cloud is set.
//
// Data Center: https://docs.atlassian.com/software/jira/docs/api/REST/9.17.0/ (Pagination;
// GET /rest/api/2/search; GET /rest/api/2/issue/{key}; GET and POST .../transitions; comments) and
// https://confluence.atlassian.com/enterprise/using-personal-access-tokens-1026032365.html.
// Cloud: https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-search/.
func NewJira(t testing.TB, cloud bool) *Tracker {
	s := &Tracker{Token: "stub" + "PersonalAccessToken", Statuses: []string{"To Do", "In Review", "Done"}, Page: 50}
	api := "/rest/api/2"
	if cloud {
		s.Token, api = "robot@example.com:stub"+"ApiToken", "/rest/api/3"
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.Calls = append(s.Calls, r.Method+" "+r.URL.RequestURI())
		if s.Limited > 0 {
			s.Limited--
			w.Header().Set("Retry-After", "0")
			reply(w, 429, map[string]string{"message": "Rate limit exceeded."})
			return
		}
		want := "Bearer " + s.Token
		if user, pass, ok := strings.Cut(s.Token, ":"); ok { // Data Center takes user and password too
			want = Basic(user, pass)
		}
		if r.Header.Get("Authorization") != want {
			s.bad(w, 401, "wrong authentication")
			return
		}
		path, ok := strings.CutPrefix(r.URL.Path, api)
		if !ok {
			s.bad(w, 404, "this server has no "+r.URL.Path)
			return
		}
		s.jira(w, r, path, cloud)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *Tracker) jira(w http.ResponseWriter, r *http.Request, path string, cloud bool) {
	q := r.URL.Query()
	if path == "/search" && !cloud || path == "/search/jql" && cloud {
		found, err := s.jql(q.Get("jql"))
		if err != nil {
			s.bad(w, 400, err.Error())
			return
		}
		from, size := 0, 50
		if n, err := strconv.Atoi(q.Get("maxResults")); err == nil {
			size = n
		}
		size = min(size, s.Page) // "If you specify a value that is higher than this number, your search results will be truncated"
		if cloud {
			from, _ = strconv.Atoi(q.Get("nextPageToken"))
		} else {
			from, _ = strconv.Atoi(q.Get("startAt"))
		}
		from = min(from, len(found))
		to := min(from+size, len(found))
		out := map[string]any{"issues": append([]any{}, found[from:to]...)}
		if cloud {
			for _, i := range out["issues"].([]any) {
				adf(i)
			}
			if out["isLast"] = to == len(found); to < len(found) {
				out["nextPageToken"] = strconv.Itoa(to)
			}
		} else {
			out["startAt"], out["maxResults"], out["total"], out["expand"] = from, size, len(found), "names,schema"
		}
		reply(w, 200, out)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 || parts[0] != "issue" {
		s.bad(w, 404, "no resource "+path)
		return
	}
	n := slices.IndexFunc(s.Items, func(i *Item) bool { return i.Key == parts[1] })
	for i := range s.Items {
		if id(i) == parts[1] {
			n = i
		}
	}
	if n < 0 {
		s.bad(w, 404, "Issue Does Not Exist")
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	switch r.Method + " " + strings.Join(parts[2:], "/") {
	case "GET ":
		i := s.issue(n)
		if cloud {
			adf(i)
		}
		if q.Get("expand") == "changelog" {
			all := []any{map[string]any{"author": map[string]any{"name": "robot", "accountId": "robot"}, "items": []any{map[string]any{"field": "status"}}}}
			for _, e := range s.Items[n].Editors {
				all = append(all, map[string]any{"author": map[string]any{"name": e}, "items": []any{map[string]any{"field": "description"}}})
			}
			i["changelog"] = map[string]any{"startAt": 0, "maxResults": len(all), "total": len(all), "histories": all}
		}
		reply(w, 200, i)
	case "GET transitions":
		var all []any
		for k, name := range s.Statuses {
			all = append(all, map[string]any{"id": strconv.Itoa(k + 11), "name": "Move to " + name, "to": map[string]any{"id": strconv.Itoa(k), "name": name}})
		}
		reply(w, 200, map[string]any{"expand": "transitions", "transitions": all})
	case "POST transitions":
		tr, _ := in["transition"].(map[string]any)
		text, _ := tr["id"].(string)
		k, err := strconv.Atoi(text)
		if text == "" {
			s.bad(w, 400, "no transition specified")
			return
		}
		if err != nil || k < 11 || k-11 >= len(s.Statuses) {
			s.bad(w, 500, "wrong transition "+text)
			return
		}
		s.Items[n].Status = s.Statuses[k-11]
		w.WriteHeader(204)
	case "GET comment":
		reply(w, 200, map[string]any{"startAt": 0, "maxResults": 50, "total": 0, "comments": []any{}})
	case "POST comment":
		s.Comments = append(s.Comments, fmt.Sprint(in["body"]))
		reply(w, 201, map[string]any{"id": "1", "body": in["body"]})
	default:
		s.bad(w, 404, r.Method+" "+path)
	}
}

func (s *Tracker) issue(n int) map[string]any {
	i := s.Items[n]
	return map[string]any{"id": id(n), "key": i.Key, "self": s.URL + "/rest/api/2/issue/" + id(n), "fields": map[string]any{
		"summary": i.Title, "description": i.Body, "labels": append([]string{}, i.Labels...), "status": map[string]any{"name": i.Status},
		"creator":  map[string]any{"name": i.Author, "key": "JIRAUSER1", "displayName": "The " + i.Author, "active": true},
		"reporter": map[string]any{"name": "somebody-else"}, "issuelinks": []any{}, "issuetype": map[string]any{"name": "Task"},
		"created": "2026-01-01T00:00:00.000+0000", "updated": "2026-01-01T00:00:00.000+0000"}}
}

// adf turns the description into the document format of Cloud, and the creator into its account.
func adf(issue any) {
	f := issue.(map[string]any)["fields"].(map[string]any)
	f["description"] = map[string]any{"type": "doc", "version": 1, "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Please fix:"}}},
		map[string]any{"type": "codeBlock", "content": []any{map[string]any{"type": "text", "text": f["description"]}}}}}
	c := f["creator"].(map[string]any)
	f["creator"] = map[string]any{"accountId": "account-" + c["name"].(string), "displayName": c["displayName"]}
}

var (
	clause = regexp.MustCompile(`^(project|labels) = "([^"]*)"$|^(status|id|key) IN \(([^)]*)\)$`)
	order  = regexp.MustCompile(` ORDER BY .*$`)
)

// jql understands clauses joined with AND, and refuses everything else.
func (s *Tracker) jql(q string) ([]any, error) {
	parts := strings.Split(order.ReplaceAllString(q, ""), " AND ")
	var out []any
	for n, i := range s.Items {
		project, _, _ := strings.Cut(i.Key, "-")
		ok := true
		for _, p := range parts {
			m := clause.FindStringSubmatch(strings.Trim(p, "()") + map[bool]string{true: ")"}[strings.Contains(p, " IN (")])
			if m == nil {
				return nil, fmt.Errorf("Error in the JQL Query: %s", p)
			}
			set := []string{}
			for _, v := range strings.Split(m[4], ",") {
				set = append(set, strings.Trim(v, ` "`))
			}
			switch m[1] + m[3] {
			case "project":
				ok = ok && m[2] == project
			case "labels":
				ok = ok && slices.Contains(i.Labels, m[2])
			case "status":
				for _, name := range set {
					if !slices.Contains(s.Statuses, name) {
						return nil, fmt.Errorf("The value '%s' does not exist for the field 'status'.", name)
					}
				}
				ok = ok && slices.Contains(set, i.Status)
			case "id":
				ok = ok && slices.Contains(set, id(n))
			case "key":
				ok = ok && slices.Contains(set, i.Key)
			}
		}
		if ok {
			out = append(out, s.issue(n))
		}
	}
	return out, nil
}

// NewLinear follows https://linear.app/developers/graphql and the public schema
// (packages/sdk/src/schema.graphql in github.com/linear/linear). It knows queries by their name.
func NewLinear(t testing.TB) *Tracker {
	s := &Tracker{Token: "lin_api_" + "stub", Statuses: []string{"Todo", "In Review", "Done"}, Page: 50}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var in struct {
			Query     string
			Variables map[string]any
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &in)
		s.Calls = append(s.Calls, in.Query)
		if r.Method != "POST" || r.Header.Get("Authorization") != s.Token { // a personal key has no Bearer
			s.bad(w, 401, "wrong authentication")
			return
		}
		if data := s.linear(in.Query, in.Variables); data != nil {
			reply(w, 200, map[string]any{"data": data})
			return
		}
		s.Bad = append(s.Bad, in.Query)
		reply(w, 200, map[string]any{"errors": []any{map[string]any{"message": "unknown query"}}})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *Tracker) node(n int) map[string]any {
	i := s.Items[n]
	labels := []any{}
	for _, l := range i.Labels {
		labels = append(labels, map[string]any{"id": l, "name": l})
	}
	none := map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}
	return map[string]any{"id": "uuid-" + i.Key, "identifier": i.Key, "title": i.Title, "description": i.Body, "priority": 0, "url": s.URL + "/issue/" + i.Key,
		"createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-01T00:00:00Z", "state": map[string]any{"name": i.Status},
		"labels":           map[string]any{"nodes": labels, "pageInfo": map[string]any{"hasNextPage": false}},
		"inverseRelations": none, "comments": none, "creator": map[string]any{"name": "The " + i.Author, "email": i.Author + "@example.com"}, "botActor": nil}
}

func (s *Tracker) linear(query string, v map[string]any) map[string]any {
	name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(query, "query "), "mutation "), "(")
	one := func(key string) int {
		return slices.IndexFunc(s.Items, func(i *Item) bool { return "uuid-"+i.Key == v[key] })
	}
	states := []any{}
	for _, n := range s.Statuses {
		kind := map[string]string{"Todo": "unstarted", "Done": "completed"}[n]
		if kind == "" {
			kind = "started"
		}
		states = append(states, map[string]any{"id": "state-" + n, "name": n, "type": kind, "position": 1})
	}
	switch {
	case strings.HasPrefix(query, "query Me"):
		return map[string]any{"viewer": map[string]any{"id": "u", "name": "robot", "email": "robot@example.com"}}
	case name == "TeamStates":
		if v["teamKey"] != "ENG" {
			return map[string]any{"teams": map[string]any{"nodes": []any{}}}
		}
		return map[string]any{"teams": map[string]any{"nodes": []any{map[string]any{"id": "team", "key": "ENG", "organization": map[string]any{"urlKey": "x"},
			"states": map[string]any{"nodes": states}}}}}
	case name == "CandidateIssues", name == "IssuesByStates":
		raw, _ := json.Marshal(v["filter"])
		var nodes []any
		for n, i := range s.Items {
			ok := strings.Contains(string(raw), strconv.Quote(i.Status))
			if m := regexp.MustCompile(`"labels":\{"some":\{"name":\{"eqIgnoreCase":"([^"]*)"`).FindAllSubmatch(raw, -1); ok {
				for _, l := range m {
					ok = ok && slices.Contains(i.Labels, string(l[1]))
				}
			}
			if ok {
				nodes = append(nodes, s.node(n))
			}
		}
		after, _ := v["after"].(string)
		from, _ := strconv.Atoi(after)
		first, _ := v["first"].(float64)
		to := min(from+min(int(first), s.Page), len(nodes))
		return map[string]any{"issues": map[string]any{"nodes": append([]any{}, nodes[min(from, to):to]...),
			"pageInfo": map[string]any{"hasNextPage": to < len(nodes), "endCursor": strconv.Itoa(to)}}}
	case strings.HasPrefix(name, "IssueStates"):
		var nodes []any
		ids, _ := v["ids"].([]any)
		for n, i := range s.Items {
			if slices.Contains(ids, any("uuid-"+i.Key)) {
				nodes = append(nodes, s.node(n))
			}
		}
		return map[string]any{"issues": map[string]any{"nodes": append([]any{}, nodes...)}}
	case name == "ResolveStateID":
		var match []any
		for _, st := range states {
			if strings.EqualFold(st.(map[string]any)["name"].(string), fmt.Sprint(v["stateName"])) {
				match = append(match, st)
			}
		}
		return map[string]any{"issue": map[string]any{"id": v["issueId"], "team": map[string]any{"states": map[string]any{"nodes": append([]any{}, match...)}}}}
	case name == "IssueUpdateState":
		if n := one("id"); n >= 0 {
			s.Items[n].Status = strings.TrimPrefix(fmt.Sprint(v["stateId"]), "state-")
			return map[string]any{"issueUpdate": map[string]any{"success": true, "issue": s.node(n)}}
		}
	case strings.HasPrefix(name, "IssueByID"), name == "query", strings.HasPrefix(query, "query($id"), strings.HasPrefix(name, "IssueComment"):
		if n := one("id"); n >= 0 {
			return map[string]any{"issue": s.node(n)}
		}
	case name == "CommentCreate":
		s.Comments = append(s.Comments, fmt.Sprint(v["body"]))
		return map[string]any{"commentCreate": map[string]any{"success": true, "comment": map[string]any{"id": "c"}}}
	}
	return nil
}
