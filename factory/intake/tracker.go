package intake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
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
}

func newTracker(e ports.Env, conn config.Connection) (*tracker, error) {
	token, err := config.Secret(conn.Token)
	if err != nil {
		return nil, err
	}
	t := &tracker{conn: conn, name: e.Route.From.Connection, token: token, project: conn.Path, labels: e.Route.From.Labels, repos: e.Route.To.Repos, query: e.Route.From.Query}
	if t.project == "" && t.name == e.Route.To.Connection {
		t.project = t.repos[0]
	}
	if t.project == "" {
		return nil, fmt.Errorf("connection %s needs a path: the project key, the team key or the repo that holds the tickets", t.name)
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
	own, _ := names[t.name].(map[string]any)
	for k, v := range own {
		s, ok := v.(string)
		if _, known := t.status[k]; !known || !ok || s == "" {
			return nil, fmt.Errorf("statuses of %s: %q is not todo, review or done with a name", t.name, k)
		}
		t.status[k] = s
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
		if err := trustCA(conn.CAFile); err != nil {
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
	// The file names a variable, never the token.
	const variable = "PROOFMILL_TRACKER_TOKEN"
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
// projects must not meet in proofmill/7.
func (t *tracker) key(identifier string) (string, error) {
	key := identifier
	if t.conn.Type != "jira" && t.conn.Type != "linear" {
		slug := strings.Trim(notKey.ReplaceAllString(t.project, "-"), "-")
		if len(slug) > 40 {
			slug = strings.Trim(slug[len(slug)-32:], "-") + fmt.Sprintf("-%x", sha256.Sum256([]byte(t.project)))[:7]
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
		return out, nil, err
	}
	if out.Author, err = t.author(ctx, issue); err != nil {
		return out, nil, fmt.Errorf("cannot read who wrote %s: %w", out.Key, err)
	}
	text, err := planInText(issue.Description)
	if err != nil {
		return out, nil, err
	}
	p, err := text.plan(t.repos)
	return out, p, err
}

// author reads who created the issue, which Sortie does not report. The rule that nobody approves
// their own request needs it, so an unknown author is an error.
func (t *tracker) author(ctx context.Context, issue domain.Issue) (string, error) {
	type person struct{ Login, Username, Name, Email, AccountID string }
	var a struct {
		User, Author *person
		Fields       struct{ Creator *person } // the reporter can be edited, the creator cannot
		Data         struct {
			Issue *struct{ Creator, BotActor *person }
		}
		Errors []struct{ Message string }
	}
	auth, method, address, body := "Bearer "+t.token, "GET", "", []byte(nil)
	id := url.PathEscape(issue.Identifier)
	switch t.conn.Type {
	case "jira":
		if strings.Contains(t.token, ":") {
			auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(t.token))
		}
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
	people := []*person{a.User, a.Author, a.Fields.Creator}
	if i := a.Data.Issue; i != nil {
		people = append(people, i.Creator, i.BotActor)
	}
	for _, p := range people {
		if p == nil {
			continue
		}
		for _, name := range []string{p.Login, p.Username, p.AccountID, p.Email, p.Name} {
			if name != "" {
				return name, nil
			}
		}
	}
	return "", fmt.Errorf("the tracker names no author")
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
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode == http.StatusOK {
			return b, err
		}
		busy := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 502 && resp.StatusCode <= 504
		if !busy || try == 4 {
			return nil, fmt.Errorf("%s", resp.Status)
		}
		delay := time.Duration(1<<try) * time.Second
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
			delay = min(time.Duration(s)*time.Second, time.Minute)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
