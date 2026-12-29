package intake

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/registry"
)

// tracker uses Sortie's own adapters for polling, paging and status changes. It adds what they
// lack: route labels, status names, a private CA, the author, the plan and a unique key.
type tracker struct {
	conn          config.Connection
	name          string // of the connection
	token         string
	endpoint      string
	project       string
	labels, repos []string
	query         string
	status        map[string]string // todo, review and done
	vouch         bool              // the route merges at once, so the gates want to know where a text comes from
}

func newTracker(e ports.Env, conn config.Connection) (*tracker, error) {
	token, err := config.Secret(conn.Token)
	if err != nil {
		return nil, err
	}
	t := &tracker{conn: conn, name: e.Route.From.Connection, token: token, project: conn.Path, labels: e.Route.From.Labels, repos: e.Route.To.Repos, query: e.Route.From.Query, vouch: e.Route.MayMerge() == 2}
	if t.project == "" && t.name == e.Route.To.Connection {
		t.project = t.repos[0]
	}
	if t.project == "" {
		return nil, fmt.Errorf("connection %s needs a path: the project key, the team key or the repo that holds the tickets", t.name)
	}
	// Ticket KAN-12 of two servers would share a branch, an approval and an undo.
	for _, r := range e.Config.Routes {
		other := e.Config.Tracker(r)
		if other.Path == "" && r.From.Connection == r.To.Connection && len(r.To.Repos) > 0 {
			other.Path = r.To.Repos[0]
		}
		if r.From.Connection == t.name || other.Type == "file" || !strings.EqualFold(other.Path, t.project) {
			continue
		}
		// On one server these are the same tickets, and two routes may do different work for them.
		sameServer := other.Type == conn.Type && strings.TrimRight(other.URL, "/") == strings.TrimRight(conn.URL, "/")
		sameRepo := r.To.Connection == e.Route.To.Connection && slices.ContainsFunc(r.To.Repos, func(repo string) bool { return slices.Contains(t.repos, repo) })
		if !sameServer || sameRepo {
			return nil, fmt.Errorf("connections %s and %s both have tickets of %s, so two jobs would have one name: give one of them a factory of its own, with its own data folder", t.name, r.From.Connection, t.project)
		}
	}
	for _, l := range append([]string{t.project}, t.labels...) {
		if strings.ContainsAny(l, "\"\\\n,") {
			return nil, fmt.Errorf("label or project %q contains a character that no query can hold", l)
		}
	}
	// On GitHub, GitLab and Gitea a status is a label, and the first label of the route is "todo".
	t.status = map[string]string{"todo": "proofmill", "review": "proofmill-review", "done": "proofmill-done"}
	switch conn.Type {
	case "jira":
		t.status = map[string]string{"todo": "To Do", "review": "In Review", "done": "Done"}
	case "linear":
		t.status = map[string]string{"todo": "Todo", "review": "In Review", "done": "Done"}
	default:
		if len(t.labels) > 0 {
			t.status["todo"], t.labels = t.labels[0], t.labels[1:]
		}
	}
	names, _ := e.Settings["statuses"].(map[string]any)
	for name := range names {
		if _, ok := e.Config.Connections[name]; !ok {
			return nil, fmt.Errorf("statuses: there is no connection %s", name)
		}
	}
	own := map[string]any{}
	for k, v := range conn.Statuses {
		own[k] = v
	}
	more, _ := names[t.name].(map[string]any)
	maps.Copy(own, more)
	for k, v := range own {
		s, ok := v.(string)
		if _, known := t.status[k]; !known || !ok || s == "" {
			return nil, fmt.Errorf("statuses of %s: %q is not todo, review or done with a name", t.name, k)
		}
		t.status[k] = s
	}
	// With another name for "todo" the first label of the route is a label like the others.
	if all := e.Route.From.Labels; len(t.labels) < len(all) && t.status["todo"] != all[0] {
		t.labels = all
	}
	base := strings.TrimRight(conn.URL, "/")
	t.endpoint = base
	switch conn.Type {
	case "github":
		if t.endpoint += "/api/v3"; base == "" || base == "https://github.com" {
			t.endpoint = "https://api.github.com"
		}
	case "gitlab":
		if base == "" {
			t.endpoint = "https://gitlab.com"
		}
	case "linear":
		if base == "" {
			t.endpoint = "https://api.linear.app/graphql"
		}
	}
	if t.endpoint == "" {
		return nil, fmt.Errorf("connection %s needs a url", t.name)
	}
	if conn.CAFile != "" {
		if err := trustCA(conn.CAFile, t.endpoint); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (t *tracker) Workflow(string) (map[string]any, error) {
	filter, err := t.filter()
	if err != nil {
		return nil, err
	}
	if t.conn.Type == "gitea" && len(t.labels) > 0 {
		if err := t.knownLabels(); err != nil {
			return nil, err
		}
	}
	// The file names a variable, never the token. Each connection has its own: the panel may check one
	// project while a run of another reads its file again, and no server may get the token of another.
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", []string{t.name, t.endpoint, t.conn.Token}))
	variable := "PROOFMILL_TRACKER_TOKEN_" + hex.EncodeToString(sum[:8])
	if err := os.Setenv(variable, t.token); err != nil {
		return nil, err
	}
	m := map[string]any{"kind": t.conn.Type, "endpoint": t.endpoint, "api_key": "$" + variable, "project": t.project,
		"active_states": []string{t.status["todo"]}, "terminal_states": []string{t.status["done"]}, "handoff_state": t.status["review"]}
	if filter != "" {
		m["query_filter"] = filter
	}
	if t.conn.Type == "jira" {
		m["api_version"] = t.jiraVersion()
	}
	return map[string]any{"tracker": m}, nil
}

// knownLabels refuses labels that Gitea would leave out of a query without a word: it looks at the
// labels of the repo only, so a label of the organization would let every ticket in.
func (t *tracker) knownLabels() error {
	have := map[string]bool{}
	for page := 1; page <= 100; page++ {
		b, err := fetch(context.Background(), "GET", fmt.Sprintf("%s/api/v1/repos/%s/labels?limit=50&page=%d", t.endpoint, t.project, page), "token "+t.token, nil)
		if err != nil {
			return fmt.Errorf("cannot read the labels of %s: %w", t.project, err)
		}
		var list []struct{ Name string }
		if err := json.Unmarshal(b, &list); err != nil {
			return err
		}
		if len(list) == 0 {
			break
		}
		for _, l := range list {
			have[l.Name] = true
		}
	}
	for _, l := range t.labels {
		if !have[l] {
			return fmt.Errorf("%q is no label of the repo %s itself, and Gitea ignores labels of the organization in a query", l, t.project)
		}
	}
	return nil
}

func (t *tracker) jiraVersion() string {
	if t.conn.Flavor == "data-center" {
		return "2"
	}
	return "3"
}

// filter joins the query and the labels of the route in the language of the tracker.
func (t *tracker) filter() (string, error) {
	var parts []string
	switch t.conn.Type {
	case "jira":
		for _, l := range t.labels {
			parts = append(parts, `labels = "`+l+`"`)
		}
		if t.query != "" {
			parts = append(parts, "("+t.query+")")
		}
		return strings.Join(parts, " AND "), nil
	case "github":
		for _, l := range t.labels {
			parts = append(parts, `label:"`+l+`"`)
		}
		if t.query != "" {
			parts = append(parts, t.query)
		}
		return strings.Join(parts, " "), nil
	case "linear":
		var and []any
		for _, l := range t.labels {
			and = append(and, map[string]any{"labels": map[string]any{"some": map[string]any{"name": map[string]any{"eqIgnoreCase": l}}}})
		}
		if t.query != "" {
			var q map[string]any
			if err := json.Unmarshal([]byte(t.query), &q); err != nil {
				return "", fmt.Errorf("the query of a Linear route is an IssueFilter in JSON: %w", err)
			}
			and = append(and, q)
		}
		if len(and) == 0 {
			return "", nil
		}
		b, err := json.Marshal(map[string]any{"and": and})
		return string(b), err
	}
	q, err := url.ParseQuery(t.query)
	if err != nil {
		return "", fmt.Errorf("the query of a %s route is a list like milestone=1.0&assignee_username=x: %w", t.conn.Type, err)
	}
	if len(t.labels) > 0 {
		if q.Has("labels") {
			return "", fmt.Errorf("the query contains labels, write them in the labels of the route")
		}
		q.Set("labels", strings.Join(t.labels, ","))
	}
	return q.Encode(), nil
}

var notKey = regexp.MustCompile(`[^A-Za-z0-9]+`)

// key makes a ticket name that is unique for the forge, because it names the branch. Issue 7 of two
// projects must not meet in proofmill/7. Where the name of the project does not survive, a part of
// its hash keeps web_app and web-app apart.
func (t *tracker) key(identifier string) (string, error) {
	key := identifier
	if t.conn.Type != "jira" && t.conn.Type != "linear" {
		slug := strings.Trim(notKey.ReplaceAllString(t.project, "-"), "-")
		if len(slug) > 40 || strings.Replace(t.project, "/", "-", 1) != slug || strings.Count(slug, "-") > 1 {
			slug = strings.Trim(slug[max(len(slug)-32, 0):], "-") + fmt.Sprintf("-%x", sha256.Sum256([]byte(strings.ToLower(t.project))))[:9]
		}
		key = slug + "-" + identifier
	}
	if !validKey.MatchString(key) {
		return "", fmt.Errorf("ticket key %q is not usable as a branch name", key)
	}
	return key, nil
}

func (t *tracker) Ticket(ctx context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	out := contract.Ticket{Title: issue.Title, Body: issue.Description, URL: issue.URL, Labels: issue.Labels}
	var err error
	if out.Key, err = t.key(issue.Identifier); err != nil {
		return out, nil, ports.Final(err)
	}
	for _, l := range t.labels {
		if t.conn.Type == "gitea" && !slices.ContainsFunc(issue.Labels, func(have string) bool { return strings.EqualFold(have, l) }) {
			return out, nil, ports.Final(fmt.Errorf("the ticket has no label %s", l))
		}
	}
	if out.Author, err = t.author(ctx, issue); err != nil {
		return out, nil, fmt.Errorf("cannot read who wrote %s: %w", out.Key, err)
	}
	if out.Editors, err = t.editors(ctx, issue, out.Author); err != nil {
		return out, nil, fmt.Errorf("cannot read who changed %s: %w", out.Key, err)
	}
	if t.vouch {
		out.Origin = t.origin(ctx, issue.Identifier, out)
	}
	text, err := planInText(issue.Description)
	if err != nil {
		return out, nil, ports.Final(err)
	}
	p, err := text.plan(t.repos)
	return out, p, ports.Final(err)
}

// ByKey reads the ticket of an earlier job. The job has the name that key made, and the tracker does
// not know it.
func (t *tracker) ByKey(ctx context.Context, key string) (contract.Ticket, error) {
	id, err := t.number(key)
	if err != nil {
		return contract.Ticket{}, err
	}
	flow, err := t.Workflow("")
	if err != nil {
		return contract.Ticket{}, err
	}
	a, err := Adapter(flow)
	if err != nil {
		return contract.Ticket{}, err
	}
	issue, err := a.FetchIssueByID(ctx, id)
	if err != nil {
		return contract.Ticket{}, err
	}
	out, _, err := t.Ticket(ctx, issue)
	return out, err
}

// number takes back what key did.
func (t *tracker) number(key string) (string, error) {
	zero, err := t.key("0")
	if err != nil {
		return "", err
	}
	id, ok := strings.CutPrefix(key, strings.TrimSuffix(zero, "0"))
	if !ok {
		return "", fmt.Errorf("%s is no ticket of %s", key, t.project)
	}
	return id, nil
}

// Adapter opens the tracker of a workflow in the way the orchestrator does.
func Adapter(flow map[string]any) (domain.TrackerAdapter, error) {
	conf, _ := flow["tracker"].(map[string]any)
	conf = maps.Clone(conf)
	kind, _ := conf["kind"].(string)
	own, _ := flow[kind].(map[string]any) // settings of one kind have a block of their own
	maps.Copy(conf, own)
	if key, ok := conf["api_key"].(string); ok {
		conf["api_key"] = os.ExpandEnv(key)
	}
	open, err := registry.Trackers.Get(kind)
	if err != nil {
		return nil, err
	}
	return open(conf)
}

// author reads who created the issue, which Sortie does not report. The rule that nobody approves
// their own request needs it, so an unknown author is an error.
func (t *tracker) author(ctx context.Context, issue domain.Issue) (string, error) {
	var a struct {
		User, Author *person
		Fields       struct{ Creator *person } // the reporter can be edited, the creator cannot
		Data         struct {
			Issue *struct{ Creator, BotActor *person }
		}
		Errors []struct{ Message string }
	}
	auth, method, address, body := t.auth(), "GET", "", []byte(nil)
	id := url.PathEscape(issue.Identifier)
	switch t.conn.Type {
	case "jira":
		address = t.endpoint + "/rest/api/" + t.jiraVersion() + "/issue/" + id + "?fields=creator"
	case "github":
		address = t.endpoint + "/repos/" + t.project + "/issues/" + id
	case "gitea":
		auth, address = "token "+t.token, t.endpoint+"/api/v1/repos/"+t.project+"/issues/"+id
	case "gitlab":
		address = t.endpoint + "/api/v4/projects/" + url.PathEscape(t.project) + "/issues/" + id
	case "linear":
		auth, method, address = t.token, "POST", t.endpoint
		body, _ = json.Marshal(map[string]any{"query": "query($id: String!) { issue(id: $id) { creator { name email } botActor { name } } }",
			"variables": map[string]string{"id": issue.ID}})
	}
	b, err := fetch(ctx, method, address, auth, body)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return "", err
	}
	if len(a.Errors) > 0 {
		return "", errors.New(a.Errors[0].Message)
	}
	people := []*person{a.User, a.Author, a.Fields.Creator}
	if i := a.Data.Issue; i != nil {
		people = append(people, i.Creator, i.BotActor)
	}
	for _, p := range people {
		if p == nil {
			continue
		}
		if name := p.String(); name != "" {
			return name, nil
		}
	}
	return "", fmt.Errorf("the tracker names no author")
}

type person struct{ Login, Username, Name, Email, AccountID string }

func (p person) String() string {
	return cmp.Or(p.Login, p.Username, p.AccountID, p.Email, p.Name)
}

func (t *tracker) auth() string {
	if t.conn.Type == "jira" && strings.Contains(t.token, ":") {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(t.token))
	}
	return "Bearer " + t.token
}

// somebody stands for an editor whom the tracker does not name. The policy file does not know them,
// so nobody can approve the plan of such a ticket.
const somebody = "somebody whom the tracker does not name"

// editors returns who changed title or text after the author wrote them. Whoever did that has
// written a part of the request, and must not approve it.
// ponytail: Gitea and Linear are not asked. Gitea's API does not say it, and the query for Linear
// needs a real server to test it on. The README says what that means.
func (t *tracker) editors(ctx context.Context, issue domain.Issue, author string) ([]string, error) {
	const most = 100 // of one page; a ticket with more changes counts as changed by somebody
	id, who := url.PathEscape(issue.Identifier), []string{}
	read := func(method, address string, body []byte, out any) error {
		b, err := fetch(ctx, method, address, t.auth(), body)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	add := func(p *person) {
		name := somebody // also for an account that is gone
		if p != nil {
			name = cmp.Or(p.String(), somebody)
		}
		if name != author && !slices.Contains(who, name) {
			who = append(who, name)
		}
	}
	switch t.conn.Type {
	default:
		return nil, nil // nobody can say
	case "jira":
		var a struct {
			Changelog *struct {
				Total     int
				Histories []struct {
					Author *person
					Items  []struct{ Field string }
				}
			}
		}
		if err := read("GET", t.endpoint+"/rest/api/"+t.jiraVersion()+"/issue/"+id+"?fields=creator&expand=changelog", nil, &a); err != nil {
			return nil, err
		}
		// The cloud returns the newest hundred, and by its description "total" counts only these.
		if a.Changelog == nil || a.Changelog.Total > len(a.Changelog.Histories) || t.conn.Flavor == "cloud" && len(a.Changelog.Histories) >= most {
			add(nil)
			return who, nil
		}
		for _, h := range a.Changelog.Histories {
			for _, i := range h.Items {
				if i.Field == "summary" || i.Field == "description" {
					add(h.Author)
				}
			}
		}
	case "gitlab":
		var notes []struct {
			System bool
			Body   string
			Author *person
		}
		if err := read("GET", fmt.Sprintf("%s/api/v4/projects/%s/issues/%s/notes?per_page=%d", t.endpoint, url.PathEscape(t.project), id, most), nil, &notes); err != nil {
			return nil, err
		}
		if len(notes) == most {
			add(nil)
		}
		for _, n := range notes {
			if n.System && (strings.HasPrefix(n.Body, "changed the description") || strings.HasPrefix(n.Body, "changed title")) {
				add(n.Author)
			}
		}
	case "github":
		type edits struct {
			TotalCount int
			Nodes      []struct{ Editor, Actor *person }
		}
		var a struct {
			Data struct {
				Repository *struct {
					Issue *struct{ UserContentEdits, TimelineItems edits }
				}
			}
			Errors []struct{ Message string }
		}
		owner, name, _ := strings.Cut(t.project, "/")
		number, err := strconv.Atoi(issue.Identifier)
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(map[string]any{"variables": map[string]any{"owner": owner, "name": name, "number": number, "most": most},
			"query": `query($owner: String!, $name: String!, $number: Int!, $most: Int!) { repository(owner: $owner, name: $name) { issue(number: $number) {
				userContentEdits(first: $most) { totalCount nodes { editor { login } } }
				timelineItems(first: $most, itemTypes: RENAMED_TITLE_EVENT) { totalCount nodes { ... on RenamedTitleEvent { actor { login } } } } } } }`})
		if err := read("POST", strings.TrimSuffix(t.endpoint, "/v3")+"/graphql", body, &a); err != nil {
			return nil, err
		}
		if len(a.Errors) > 0 {
			return nil, errors.New(a.Errors[0].Message)
		}
		if a.Data.Repository == nil || a.Data.Repository.Issue == nil {
			return nil, errors.New("the tracker does not show the ticket")
		}
		i := a.Data.Repository.Issue
		for _, e := range []edits{i.UserContentEdits, i.TimelineItems} {
			if e.TotalCount > len(e.Nodes) {
				add(nil)
			}
			for _, n := range e.Nodes {
				if n.Editor == nil {
					n.Editor = n.Actor
				}
				add(n.Editor)
			}
		}
	}
	return who, nil
}

// fetch reads once, or again while the tracker is busy. The orchestrator starts a job only once, so
// a short rate limit must not end it.
func fetch(ctx context.Context, method, address, auth string, body []byte) ([]byte, error) {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		delay := time.Duration(1<<try) * time.Second
		resp, err := client.Do(req)
		if err == nil {
			var b []byte
			b, err = io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
			if err == nil && resp.StatusCode == http.StatusOK {
				return b, nil
			}
			if err == nil {
				err = errors.New(resp.Status)
				busy := false
				if busy, delay = ports.Busy(resp, b, try); !busy {
					return nil, err
				}
				err = fmt.Errorf("%s: the tracker is busy and asks to slow down", resp.Status)
			}
		}
		if try == 4 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
