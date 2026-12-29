package stub

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Item is one ticket of a stub tracker.
type Item struct {
	Key, Title, Body, Author, Status string
	Labels                           []string
	Editors                          []string // people who changed the description
	SoftBreaks                       bool     // Cloud: the lines were typed with Shift+Enter
	Moved                            []string // Jira: when the status changed, after the first time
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

	Transitions map[string][]string // Jira: the statuses reachable from a status; nil means all from all
	Required    []string            // Jira: fields that the screen of a transition demands
	Stale       bool                // Jira Cloud: the first search after a transition is behind

	before map[int]string // the statuses that the search index still holds
	bodies map[int]any    // comments as they were posted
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

const jiraTime = "2006-01-02T15:04:05.000-0700"

func id(n int) string { return strconv.Itoa(10001 + n) }

// NewJira is a Jira Data Center, or a Jira Cloud when cloud is set. A context path, like /jira,
// puts the server below it.
//
// Data Center: https://docs.atlassian.com/software/jira/docs/api/REST/9.17.0/ (Pagination;
// GET /rest/api/2/search; GET /rest/api/2/issue/{key}; GET and POST .../transitions; comments) and
// https://confluence.atlassian.com/enterprise/using-personal-access-tokens-1026032365.html.
// Cloud: https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-search/.
func NewJira(t testing.TB, cloud bool, context ...string) *Tracker {
	s := &Tracker{Token: "stub" + "PersonalAccessToken", Statuses: []string{"To Do", "In Review", "Done"}, Page: 50}
	api := "/rest/api/2"
	if cloud {
		s.Token, api = "robot@example.com:stub"+"ApiToken", "/rest/api/3"
	}
	below := strings.Join(context, "")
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
		path, ok := strings.CutPrefix(r.URL.Path, below+api)
		if !ok {
			s.bad(w, 404, "this server has no "+r.URL.Path)
			return
		}
		s.jira(w, r, path, cloud)
	}))
	s.Server.URL += below
	t.Cleanup(s.Close)
	return s
}

func (s *Tracker) jira(w http.ResponseWriter, r *http.Request, path string, cloud bool) {
	q := r.URL.Query()
	fields := strings.FieldsFunc(strings.Join(q["fields"], ","), func(c rune) bool { return c == ',' })
	if path == "/search" && !cloud || path == "/search/jql" && cloud {
		// The index of Cloud is behind the issues, unless the call asks to reconcile them.
		now := map[int]string{}
		if cloud {
			named := strings.Split(strings.Join(q["reconcileIssues"], ","), ",")
			for n, old := range s.before {
				if !slices.Contains(named, id(n)) {
					now[n], s.Items[n].Status = s.Items[n].Status, old
				}
			}
			s.before = nil
			defer func() {
				for n, status := range now {
					s.Items[n].Status = status
				}
			}()
			if len(fields) == 0 {
				fields = []string{"id"} // the default of Cloud, without even the key
			}
		}
		found, err := s.jql(q.Get("jql"), cloud || q.Get("validateQuery") != "false")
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
		issues := []any{}
		for _, n := range found[from:to] {
			issues = append(issues, s.issue(n, cloud, fields))
		}
		out := map[string]any{"issues": issues}
		if cloud {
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
	if len(parts) == 3 && parts[0] == "project" && parts[2] == "statuses" && r.Method == "GET" { // one entry for each type of issue
		all := []any{}
		for k, name := range s.Statuses {
			all = append(all, map[string]any{"id": strconv.Itoa(k), "name": name})
		}
		reply(w, 200, []any{map[string]any{"id": "3", "name": "Task", "subtask": false, "statuses": all}})
		return
	}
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
		i := s.issue(n, cloud, fields)
		if q.Get("expand") == "changelog" {
			i["changelog"] = s.changelog(n, cloud)
		}
		reply(w, 200, i)
	case "PUT ":
		s.labels(w, n, in)
	case "GET transitions":
		all := []any{}
		for k, name := range s.Statuses {
			if s.reachable(n, name) {
				all = append(all, map[string]any{"id": strconv.Itoa(k + 11), "name": "Move to " + name, "to": map[string]any{"id": strconv.Itoa(k), "name": name}})
			}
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
		to := s.Statuses[k-11]
		if !s.reachable(n, to) {
			s.bad(w, 400, "transition "+text+" is not valid for this issue")
			return
		}
		set, _ := in["fields"].(map[string]any)
		for _, f := range s.Required {
			if set[f] == nil {
				s.bad(w, 400, "field "+f+" is required")
				return
			}
		}
		if s.Stale && cloud {
			if s.before == nil {
				s.before = map[int]string{}
			}
			s.before[n] = s.Items[n].Status
		}
		s.Items[n].Status = to
		s.Items[n].Moved = append(s.Items[n].Moved, time.Now().Format(jiraTime))
		w.WriteHeader(204)
	case "GET comment":
		s.comments(w, n, q, cloud)
	case "POST comment":
		// Cloud takes a document, Data Center takes text.
		if cloud {
			doc, _ := in["body"].(map[string]any)
			if doc["type"] != "doc" || doc["version"] != 1.0 {
				s.bad(w, 400, "Comment body is not valid!")
				return
			}
		} else if text, _ := in["body"].(string); text == "" {
			s.bad(w, 400, "Comment body can not be empty!")
			return
		}
		if s.bodies == nil {
			s.bodies = map[int]any{}
		}
		s.bodies[len(s.Comments)] = in["body"]
		s.Comments = append(s.Comments, fmt.Sprint(in["body"]))
		reply(w, 201, map[string]any{"id": strconv.Itoa(len(s.Comments)), "body": in["body"]})
	default:
		s.bad(w, 404, r.Method+" "+path)
	}
}

func (s *Tracker) reachable(n int, to string) bool {
	return s.Transitions == nil || slices.Contains(s.Transitions[s.Items[n].Status], to)
}

// labels edits the labels of an issue, all of them or none.
func (s *Tracker) labels(w http.ResponseWriter, n int, in map[string]any) {
	update, _ := in["update"].(map[string]any)
	edits, _ := update["labels"].([]any)
	if len(in) != 1 || len(update) != 1 || len(edits) == 0 {
		s.bad(w, 400, "only update.labels can be edited here")
		return
	}
	labels := slices.Clone(s.Items[n].Labels)
	for _, e := range edits {
		op, _ := e.(map[string]any)
		add, adds := op["add"].(string)
		remove, removes := op["remove"].(string)
		switch {
		case len(op) != 1 || !adds && !removes:
			s.bad(w, 400, "a label is added or removed")
			return
		case strings.Contains(add+remove, " "):
			s.bad(w, 400, "The label '"+add+remove+"' contains spaces which is invalid.")
			return
		case removes:
			labels = slices.DeleteFunc(labels, func(l string) bool { return l == remove })
		case !slices.Contains(labels, add):
			labels = append(labels, add)
		}
	}
	s.Items[n].Labels = labels
	w.WriteHeader(204)
}

func (s *Tracker) comments(w http.ResponseWriter, n int, q url.Values, cloud bool) {
	order := q.Get("orderBy")
	if order != "" && order != "created" && order != "+created" && order != "-created" {
		s.bad(w, 400, "cannot order comments by "+order)
		return
	}
	all := []any{}
	for k, text := range s.Comments {
		body := s.bodies[k]
		if body == nil && cloud {
			body = document(map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": text}}})
		} else if body == nil {
			body = text
		}
		at := time.Date(2026, 1, 1, 0, 0, k, 0, time.UTC).Format("2006-01-02T15:04:05.000-0700")
		all = append(all, map[string]any{"id": strconv.Itoa(k + 1), "author": user("robot", cloud), "body": body, "created": at, "updated": at})
	}
	if order == "-created" {
		slices.Reverse(all)
	}
	from, _ := strconv.Atoi(q.Get("startAt"))
	size := 50
	if m, err := strconv.Atoi(q.Get("maxResults")); err == nil {
		size = m
	}
	size = min(size, s.Page)
	from = min(from, len(all))
	reply(w, 200, map[string]any{"startAt": from, "maxResults": size, "total": len(all), "comments": all[from:min(from+size, len(all))]})
}

// user is a person as a Jira names them: Cloud knows accounts, Data Center knows names.
func user(name string, cloud bool) map[string]any {
	if cloud {
		return map[string]any{"accountId": "account-" + name, "displayName": "The " + name, "accountType": "atlassian"}
	}
	return map[string]any{"name": name, "key": "JIRAUSER1", "displayName": "The " + name, "active": true}
}

// changelog of Cloud holds the newest 100 changes only, and its total counts what is on the page.
func (s *Tracker) changelog(n int, cloud bool) map[string]any {
	change := func(who, field, at string) any {
		return map[string]any{"author": user(who, cloud), "created": at, "items": []any{map[string]any{"field": field}}}
	}
	const old = "2026-01-01T00:00:00.000+0000"
	all := []any{change("robot", "status", old)}
	for _, e := range s.Items[n].Editors {
		all = append(all, change(e, "description", old))
	}
	for _, at := range s.Items[n].Moved {
		all = append(all, change("robot", "status", at))
	}
	size := len(all)
	if cloud {
		slices.Reverse(all)
		all, size = all[:min(len(all), 100)], 100
	}
	return map[string]any{"startAt": 0, "maxResults": size, "total": len(all), "histories": all}
}

// issue gives the named fields of an issue, or all of them when none is named.
func (s *Tracker) issue(n int, cloud bool, fields []string) map[string]any {
	i := s.Items[n]
	var description any // an empty description is null
	switch {
	case i.Body == "":
	case cloud:
		description = adf(i)
	default:
		description = i.Body
	}
	all := map[string]any{
		"summary": i.Title, "description": description, "labels": append([]string{}, i.Labels...), "status": map[string]any{"name": i.Status},
		"creator":  user(i.Author, cloud),
		"reporter": user("somebody-else", cloud), "issuelinks": []any{}, "issuetype": map[string]any{"name": "Task"},
		"created": "2026-01-01T00:00:00.000+0000", "updated": "2026-01-01T00:00:00.000+0000"}
	if slices.Equal(fields, []string{"id"}) {
		return map[string]any{"id": id(n)}
	}
	if len(fields) > 0 && !slices.Contains(fields, "*all") && !slices.Contains(fields, "*navigable") {
		maps.DeleteFunc(all, func(name string, _ any) bool { return !slices.Contains(fields, name) })
	}
	api := "/rest/api/2"
	if cloud {
		api = "/rest/api/3"
	}
	return map[string]any{"id": id(n), "key": i.Key, "self": s.URL + api + "/issue/" + id(n), "fields": all}
}

func document(content ...any) map[string]any {
	return map[string]any{"type": "doc", "version": 1, "content": content}
}

// adf is the description in the document format of Cloud: a code block, or one paragraph with hard
// breaks when the lines were typed with Shift+Enter.
func adf(i *Item) map[string]any {
	text := func(t string) map[string]any { return map[string]any{"type": "text", "text": t} }
	intro := map[string]any{"type": "paragraph", "content": []any{text("Please fix:")}}
	lines := strings.Split(strings.TrimRight(i.Body, "\n"), "\n")
	if !i.SoftBreaks || len(lines) < 2 {
		return document(intro, map[string]any{"type": "codeBlock", "content": []any{text(i.Body)}})
	}
	var content []any
	for k, line := range lines {
		if k > 0 {
			content = append(content, map[string]any{"type": "hardBreak"})
		}
		if line != "" { // a text node is never empty
			content = append(content, text(line))
		}
	}
	return document(intro, map[string]any{"type": "paragraph", "content": content})
}

var (
	clause = regexp.MustCompile(`^(project|labels) = "([^"]*)"$|^(status|id|key) IN \(([^)]*)\)$`)
	order  = regexp.MustCompile(` ORDER BY (priority ASC, created ASC|created ASC|key ASC)$`)
)

// jql understands clauses joined with AND, and refuses everything else. It returns the indexes of
// the items found. With validate, an issue named by id or key has to exist.
func (s *Tracker) jql(q string, validate bool) ([]int, error) {
	parts := strings.Split(order.ReplaceAllString(q, ""), " AND ")
	wanted := make([][]string, len(parts))
	for k, p := range parts {
		m := clause.FindStringSubmatch(strings.Trim(p, "()") + map[bool]string{true: ")"}[strings.Contains(p, " IN (")])
		if m == nil {
			return nil, fmt.Errorf("Error in the JQL Query: %s", p)
		}
		set := []string{m[1] + m[3], m[2]}
		if m[3] != "" {
			set = set[:1]
			for _, v := range strings.Split(m[4], ",") {
				set = append(set, strings.Trim(v, ` "`))
			}
		}
		wanted[k] = set
		for _, v := range set[1:] {
			var known bool
			switch set[0] {
			case "project": // an empty tracker can be asked about any project
				known = len(s.Items) == 0 || slices.ContainsFunc(s.Items, func(i *Item) bool { return strings.HasPrefix(i.Key, v+"-") })
			case "status":
				known = slices.Contains(s.Statuses, v)
			case "key":
				known = !validate || slices.ContainsFunc(s.Items, func(i *Item) bool { return i.Key == v })
			case "id":
				n, err := strconv.Atoi(v)
				known = !validate || err == nil && n >= 10001 && n < 10001+len(s.Items)
			default:
				known = true
			}
			if !known {
				return nil, fmt.Errorf("The value '%s' does not exist for the field '%s'.", v, set[0])
			}
		}
	}
	var out []int
	for n, i := range s.Items {
		project, _, _ := strings.Cut(i.Key, "-")
		ok := true
		for _, set := range wanted {
			switch set[0] {
			case "project":
				ok = ok && set[1] == project
			case "labels":
				ok = ok && slices.Contains(i.Labels, set[1])
			case "status":
				ok = ok && slices.Contains(set[1:], i.Status)
			case "id":
				ok = ok && slices.Contains(set[1:], id(n))
			case "key":
				ok = ok && slices.Contains(set[1:], i.Key)
			}
		}
		if ok {
			out = append(out, n)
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
		if s.Limited > 0 { // https://linear.app/developers/rate-limiting
			s.Limited--
			w.Header().Set("Retry-After", "0")
			reply(w, 429, graphError("Rate limit exceeded", "ratelimited", "RATELIMITED"))
			return
		}
		if r.Method != "POST" || r.Header.Get("Authorization") != s.Token { // a personal key has no Bearer
			s.Bad = append(s.Bad, "wrong authentication")
			reply(w, 401, graphError("Authentication required", "authentication error", "AUTHENTICATION_ERROR"))
			return
		}
		err := valid(in.Query, in.Variables)
		var data map[string]any
		if err == nil {
			data, err = s.linear(in.Query, in.Variables)
		}
		if err != nil {
			s.Bad = append(s.Bad, err.Error()+": "+in.Query)
			kind, code := "graphql error", "GRAPHQL_VALIDATION_FAILED"
			if strings.HasPrefix(err.Error(), "Entity not found") {
				kind, code = "invalid input", "INPUT_ERROR"
			}
			reply(w, 200, graphError(err.Error(), kind, code))
			return
		}
		reply(w, 200, map[string]any{"data": data})
	}))
	t.Cleanup(s.Close)
	return s
}

func graphError(message, kind, code string) map[string]any {
	return map[string]any{"errors": []any{map[string]any{"message": message, "extensions": map[string]any{"type": kind, "code": code}}}}
}

// queries holds a digest of the exact text of every query that is answered, by operation name. A
// real server refuses the whole query for one unknown field, so a changed text is checked against
// the public schema before its digest is changed here.
var queries = map[string]string{
	"":                          "f6ada7ba8bb2fddb", // the author of one issue
	"Me":                        "5d6ca0e4952d0a8c",
	"TeamStates":                "909a9e82d5fac2ad",
	"CandidateIssues":           "bd06e86b657fb5df",
	"IssuesByStates":            "b7b7ad22a24393df",
	"IssueByID":                 "4fc05a0398ffcb51",
	"IssueComments":             "a81ff1fa79feb0bb",
	"IssueCommentChanges":       "4c0efe844264e9b1",
	"IssueStatesByIDs":          "f42d7f2fd0e5b039",
	"IssueStatesAndLabelsByIDs": "3a9c735bc31d8621",
	"IssueStatesByNumbers":      "e859311ddb02b2e5",
	"ResolveStateID":            "65622c233dd8d52e",
	"IssueUpdateState":          "188fe69eb29c68af",
	"CommentCreate":             "d2fe8593fc879b06",
}

var (
	operation = regexp.MustCompile(`^(?:query|mutation) ?(\w*)`)
	variable  = regexp.MustCompile(`\$(\w+): ([\w\[\]!]+)`)
)

// valid refuses an unknown query, and variables that do not fit what the query declares.
func valid(query string, v map[string]any) error {
	m := operation.FindStringSubmatch(query)
	if m == nil {
		return errors.New("unknown query")
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(query)))[:16]; queries[m[1]] != digest {
		return fmt.Errorf("unknown query %q with digest %s", m[1], digest)
	}
	head, _, _ := strings.Cut(query, "{")
	for _, d := range variable.FindAllStringSubmatch(head, -1) {
		name, kind := d[1], d[2]
		value := v[name]
		if value == nil && !strings.HasSuffix(kind, "!") {
			continue
		}
		list, isList := value.([]any)
		if !strings.HasPrefix(kind, "[") {
			list = []any{value}
		} else if !isList {
			return fmt.Errorf("variable $%s must be %s", name, kind)
		}
		for _, one := range list {
			var ok bool
			switch strings.Trim(kind, "[]!") {
			case "String", "ID":
				_, ok = one.(string)
			case "Int":
				f, number := one.(float64)
				ok = number && f == math.Trunc(f)
			case "Float":
				_, ok = one.(float64)
			default: // the filters
				_, ok = one.(map[string]any)
			}
			if !ok {
				return fmt.Errorf("variable $%s must be %s", name, kind)
			}
		}
	}
	return nil
}

func (s *Tracker) node(n int) map[string]any {
	i := s.Items[n]
	labels := []any{}
	for _, l := range i.Labels {
		labels = append(labels, map[string]any{"id": l, "name": l})
	}
	_, number, _ := strings.Cut(i.Key, "-")
	seq, _ := strconv.Atoi(number)
	none := map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}
	return map[string]any{"id": "uuid-" + i.Key, "identifier": i.Key, "number": seq, "title": i.Title, "description": i.Body, "priority": 0, "url": s.URL + "/issue/" + i.Key,
		"createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-01T00:00:00Z", "state": map[string]any{"name": i.Status},
		"labels":           map[string]any{"nodes": labels, "pageInfo": map[string]any{"hasNextPage": false}},
		"inverseRelations": none, "comments": none, "creator": map[string]any{"name": "The " + i.Author, "email": i.Author + "@example.com"}, "botActor": nil}
}

// linear answers a query that valid has let through.
func (s *Tracker) linear(query string, v map[string]any) (map[string]any, error) {
	name := operation.FindStringSubmatch(query)[1]
	// issue finds the issue that a variable names, by its UUID or its identifier.
	issue := func(key string) (int, error) {
		n := slices.IndexFunc(s.Items, func(i *Item) bool { return "uuid-"+i.Key == v[key] || i.Key == v[key] })
		if n < 0 {
			return n, errors.New("Entity not found: Issue")
		}
		return n, nil
	}
	states := []any{}
	for _, n := range s.Statuses {
		kind := map[string]string{"Todo": "unstarted", "Done": "completed"}[n]
		if kind == "" {
			kind = "started"
		}
		states = append(states, map[string]any{"id": "state-" + n, "name": n, "type": kind, "position": 1})
	}
	switch name {
	case "Me":
		return map[string]any{"viewer": map[string]any{"id": "u", "name": "robot", "email": "robot@example.com"}}, nil
	case "TeamStates":
		if v["teamKey"] != "ENG" {
			return map[string]any{"teams": map[string]any{"nodes": []any{}}}, nil
		}
		return map[string]any{"teams": map[string]any{"nodes": []any{map[string]any{"id": "team", "key": "ENG", "organization": map[string]any{"urlKey": "x"},
			"states": map[string]any{"nodes": states}}}}}, nil
	case "CandidateIssues", "IssuesByStates":
		filter := v["filter"].(map[string]any)
		if filter["team"] == nil || filter["state"] == nil {
			return nil, errors.New("the filter names no team or no state")
		}
		if _, err := matches(&Item{}, filter); err != nil {
			return nil, err
		}
		var nodes []any
		for n, i := range s.Items {
			if ok, _ := matches(i, filter); ok {
				nodes = append(nodes, s.node(n))
			}
		}
		after, _ := v["after"].(string)
		from, _ := strconv.Atoi(after)
		first, _ := v["first"].(float64)
		to := min(from+min(int(first), s.Page), len(nodes))
		return map[string]any{"issues": map[string]any{"nodes": append([]any{}, nodes[min(from, to):to]...),
			"pageInfo": map[string]any{"hasNextPage": to < len(nodes), "endCursor": strconv.Itoa(to)}}}, nil
	case "IssueStatesByIDs", "IssueStatesAndLabelsByIDs", "IssueStatesByNumbers":
		ids, _ := v["ids"].([]any)
		numbers, _ := v["numbers"].([]any)
		nodes := []any{}
		for n, i := range s.Items {
			team, number, _ := strings.Cut(i.Key, "-")
			seq, _ := strconv.ParseFloat(number, 64)
			if slices.Contains(ids, any("uuid-"+i.Key)) || team == v["teamKey"] && slices.Contains(numbers, any(seq)) {
				nodes = append(nodes, s.node(n))
			}
		}
		return map[string]any{"issues": map[string]any{"nodes": nodes}}, nil
	case "ResolveStateID":
		n, err := issue("issueId")
		if err != nil {
			return nil, err
		}
		match := []any{}
		for _, st := range states {
			if strings.EqualFold(st.(map[string]any)["name"].(string), fmt.Sprint(v["stateName"])) {
				match = append(match, st)
			}
		}
		return map[string]any{"issue": map[string]any{"id": "uuid-" + s.Items[n].Key, "team": map[string]any{"states": map[string]any{"nodes": match}}}}, nil
	case "IssueUpdateState":
		n, err := issue("id")
		if err != nil {
			return nil, err
		}
		state, ok := strings.CutPrefix(fmt.Sprint(v["stateId"]), "state-")
		if !ok || !slices.Contains(s.Statuses, state) {
			return nil, errors.New("Entity not found: WorkflowState")
		}
		s.Items[n].Status = state
		return map[string]any{"issueUpdate": map[string]any{"success": true, "issue": s.node(n)}}, nil
	case "CommentCreate":
		if _, err := issue("issueId"); err != nil {
			return nil, err
		}
		s.Comments = append(s.Comments, fmt.Sprint(v["body"]))
		return map[string]any{"commentCreate": map[string]any{"success": true, "comment": map[string]any{"id": "c"}}}, nil
	default: // the reads of one issue
		n, err := issue("id")
		if err != nil {
			return nil, err
		}
		node := s.node(n)
		if name == "IssueComments" {
			all := []any{}
			for k, text := range s.Comments {
				all = append(all, map[string]any{"id": "c" + strconv.Itoa(k), "body": text, "createdAt": "2026-01-01T00:00:00Z", "updatedAt": "2026-01-01T00:00:00Z",
					"user": map[string]any{"id": "u", "displayName": "robot", "name": "robot", "email": "robot@example.com", "app": false}, "botActor": nil, "externalUser": nil})
			}
			node["comments"] = map[string]any{"nodes": all, "pageInfo": map[string]any{"hasNextPage": false}}
		}
		return map[string]any{"issue": node}, nil
	}
}

// matches applies the parts of an IssueFilter that are known here, and refuses any other.
func matches(i *Item, filter map[string]any) (bool, error) {
	// at follows a path of objects that hold one key each.
	at := func(v any, path ...string) any {
		for _, key := range path {
			m, _ := v.(map[string]any)
			if len(m) != 1 {
				return nil
			}
			v = m[key]
		}
		return v
	}
	all := true
	for key, v := range filter {
		var ok, known bool
		switch key {
		case "team":
			var team string
			team, known = at(v, "key", "eq").(string)
			ok = strings.HasPrefix(i.Key, team+"-")
		case "state":
			var names []any
			names, known = at(v, "name", "in").([]any)
			ok = slices.Contains(names, any(i.Status))
		case "labels":
			var label string
			label, known = at(v, "some", "name", "eqIgnoreCase").(string)
			ok = slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, label) })
		case "and":
			var each []any
			each, known = v.([]any)
			ok = true
			for _, e := range each {
				sub, is := e.(map[string]any)
				if !is {
					return false, errors.New("unknown filter in and")
				}
				one, err := matches(i, sub)
				if err != nil {
					return false, err
				}
				ok = ok && one
			}
		}
		if !known {
			return false, fmt.Errorf("unknown filter %q", key)
		}
		all = all && ok
	}
	return all, nil
}
