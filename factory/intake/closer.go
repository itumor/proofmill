package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
	"github.com/itumor/proofmill/internal/registry"
)

// labelled says that a status is a label, and that open or closed is something else.
func (t *tracker) labelled() bool { return t.conn.Type != "jira" && t.conn.Type != "linear" }

// adapter opens the tracker without the variable that Workflow sets: a run may hold the token of
// another tracker in it at this moment.
func (t *tracker) adapter(active, handoff string) (domain.TrackerAdapter, error) {
	open, err := registry.Trackers.Get(t.conn.Type)
	if err != nil {
		return nil, err
	}
	conf := map[string]any{"kind": t.conn.Type, "endpoint": t.endpoint, "api_key": t.token, "project": t.project,
		"active_states": []string{active}, "terminal_states": []string{t.status["done"]}}
	if handoff != "" {
		conf["handoff_state"] = handoff
	}
	if t.conn.Type == "jira" {
		conf["api_version"] = t.jiraVersion()
	}
	return open(conf)
}

// ending is a ticket at the moment when its job is over.
type ending struct {
	domain.Issue
	done bool // closed, or in the status "done"
	said bool // our comment is there, so an earlier call did a part of the work
}

// Closed asks whether somebody closed the ticket.
func (t *tracker) Closed(ctx context.Context, ticket contract.Ticket) (bool, error) {
	a, err := t.adapter(t.status["todo"], t.status["review"])
	if err != nil {
		return false, err
	}
	now, err := t.now(ctx, a, ticket)
	return now.done, err
}

func (t *tracker) ending(ctx context.Context, a domain.TrackerAdapter, e ports.Ended) (ending, error) {
	out, err := t.now(ctx, a, e.Ticket)
	if err != nil {
		return out, err
	}
	list, err := a.FetchIssueComments(ctx, out.ID)
	if err != nil {
		return out, err
	}
	mark, _, _ := strings.Cut(e.Comment, "\n")
	out.said = slices.ContainsFunc(list, func(c domain.Comment) bool { return strings.Contains(c.Body, mark) })
	return out, nil
}

// now reads the ticket, and refuses one that is not the ticket of the job.
func (t *tracker) now(ctx context.Context, a domain.TrackerAdapter, ticket contract.Ticket) (ending, error) {
	var out ending
	id, err := t.number(ticket.Key)
	if err != nil {
		return out, fmt.Errorf("%w: %w", ports.ErrOtherTicket, err)
	}
	if !t.owns(id) {
		return out, fmt.Errorf("%w: %s is no ticket of %s", ports.ErrOtherTicket, ticket.Key, t.project)
	}
	if out.Issue, err = a.FetchIssueByID(ctx, id); err != nil {
		return out, err
	}
	if out.URL != ticket.URL {
		return out, fmt.Errorf("%w: its address was %s, and %s is at %s", ports.ErrOtherTicket, ticket.URL, ticket.Key, out.URL)
	}
	out.done, err = t.over(ctx, out.Issue)
	return out, err
}

// owns says whether id, as number returns it, can be a ticket of this project.
func (t *tracker) owns(id string) bool {
	if t.labelled() {
		_, err := strconv.Atoi(id)
		return err == nil
	}
	return strings.HasPrefix(strings.ToLower(id), strings.ToLower(t.project)+"-")
}

// over says whether the ticket is closed, or in the status "done".
func (t *tracker) over(ctx context.Context, issue domain.Issue) (bool, error) {
	if !t.labelled() {
		return strings.EqualFold(issue.State, t.status["done"]), nil
	}
	var now struct{ State string }
	err := t.read(ctx, t.address(issue.Identifier), &now)
	return now.State == "closed", err
}

// FindTicket looks up a ticket that a label names. The adapters return labels in lower case, so the key
// may have lost its capitals.
func (t *tracker) FindTicket(ctx context.Context, key string) (ports.Found, error) {
	var out ports.Found
	zero, err := t.key("0")
	if err != nil {
		return out, ports.Final(err)
	}
	place := strings.TrimSuffix(zero, "0") // what key puts before the number; nothing on Jira and Linear
	if len(key) < len(place) || !strings.EqualFold(key[:len(place)], place) || !t.owns(key[len(place):]) {
		return out, fmt.Errorf("%w: %s is no ticket of %s", ports.ErrNotFound, key, t.project)
	}
	a, err := t.adapter(t.status["todo"], t.status["review"])
	if err != nil {
		return out, err
	}
	issue, err := a.FetchIssueByID(ctx, strings.ToUpper(key[len(place):])) // Jira and Linear write their keys so
	if err != nil {
		// GitHub answers 410 for a ticket that somebody deleted.
		if te, ok := errors.AsType[*domain.TrackerError](err); domain.IsNotFound(err) || ok && te.Status == http.StatusGone {
			err = fmt.Errorf("%w: %w", ports.ErrNotFound, err)
		}
		return out, err
	}
	if out.Key, err = t.key(issue.Identifier); err != nil {
		return out, ports.Final(err)
	}
	out.Labels = issue.Labels
	out.Closed, err = t.over(ctx, issue)
	return out, err
}

// Close comments first and moves the ticket then. So the comment tells a call that was cut off from
// a person who closed the ticket.
func (t *tracker) Close(ctx context.Context, e ports.Ended) (string, error) {
	a, err := t.adapter(t.status["todo"], t.status["review"])
	if err != nil {
		return "", err
	}
	now, err := t.ending(ctx, a, e)
	if err != nil {
		return "", err
	}
	switch kept, err := t.theirs(ctx, now, e, t.status["done"]); {
	case kept != "" || err != nil:
		return kept, err
	case now.done && !t.labelled():
		return "", nil // an earlier call did it all
	}
	if !now.said {
		if _, err := a.CommentIssue(ctx, now.ID, e.Comment); err != nil {
			return "", err
		}
	}
	return "", a.TransitionIssue(ctx, now.ID, t.status["done"])
}

// theirs says what a person did to the ticket since the job read it, or "". half is the status in which a call
// that was cut off after our comment leaves an open ticket.
func (t *tracker) theirs(ctx context.Context, now ending, e ports.Ended, half string) (string, error) {
	same := func(a, b string) bool {
		return strings.TrimSpace(strings.ReplaceAll(a, "\r", "")) == strings.TrimSpace(strings.ReplaceAll(b, "\r", ""))
	}
	switch {
	case now.done && !now.said:
		return "somebody closed the ticket already", nil
	case !same(now.Title, e.Ticket.Title) || !same(now.Description, e.Ticket.Body):
		return "somebody changed the text of the ticket after the job had read it", nil
	case now.done:
		return "", nil
	}
	want := t.status["review"]
	if e.First {
		want = t.status["todo"]
	}
	if !strings.EqualFold(now.State, want) && !(now.said && strings.EqualFold(now.State, half)) && !t.unmoved(now.State, e) {
		return fmt.Sprintf("somebody moved the ticket: its status is %q and not %q", now.State, want), nil
	}
	again, err := t.reopened(ctx, now.Identifier, e)
	if err != nil || !again {
		return "", err
	}
	return "somebody opened the ticket again after the merge", nil
}

// Part comments first, like Close, and takes the labels of the factory away then. "todo" goes first, so a call
// that was cut off leaves no ticket that starts again. On Jira and Linear a status is no label, and it stays.
func (t *tracker) Part(ctx context.Context, e ports.Ended) (string, error) {
	a, err := t.adapter(t.status["todo"], t.status["review"])
	if err != nil {
		return "", err
	}
	now, err := t.ending(ctx, a, e)
	if err != nil {
		return "", err
	}
	if now.done { // the factory leaves this ticket open, so a person closed it
		return "somebody closed the ticket already", nil
	}
	if kept, err := t.theirs(ctx, now, e, ""); kept != "" || err != nil {
		return kept, err
	}
	if !now.said {
		if _, err := a.CommentIssue(ctx, now.ID, e.Comment); err != nil {
			return "", err
		}
	}
	if !t.labelled() {
		return "", nil
	}
	for _, name := range []string{"todo", "review"} {
		if err := a.RemoveLabel(ctx, now.ID, t.status[name]); err != nil {
			return "", err
		}
	}
	return "", nil
}

// Comment writes text below the ticket and leaves its status alone.
func (t *tracker) Comment(ctx context.Context, ticket contract.Ticket, text string) error {
	a, err := t.adapter(t.status["todo"], t.status["review"])
	if err != nil {
		return err
	}
	now, err := t.now(ctx, a, ticket)
	if err != nil {
		return err
	}
	_, err = a.CommentIssue(ctx, now.ID, text)
	return err
}

// unmoved says that the ticket still has the label with which the job took it: the run ended before the
// orchestrator moved it on. On Jira and Linear the log does not hold the status, so there nobody can tell.
func (t *tracker) unmoved(state string, e ports.Ended) bool {
	todo := t.status["todo"]
	return t.labelled() && e.Newest && strings.EqualFold(state, todo) &&
		slices.ContainsFunc(e.Ticket.Labels, func(l string) bool { return strings.EqualFold(l, todo) })
}

// Reopen brings the ticket back to "review": a person has to look, and the factory must not begin
// again by itself, as it would with "todo".
func (t *tracker) Reopen(ctx context.Context, e ports.Ended) (string, error) {
	a, err := t.adapter(t.status["review"], "") // the adapters open a closed ticket only for an active status
	if err != nil {
		return "", err
	}
	now, err := t.ending(ctx, a, e)
	if err != nil {
		return "", err
	}
	if back := strings.EqualFold(now.State, t.status["review"]); !now.done && now.said && back {
		return "", nil // an earlier call did it
	} else if !now.done && !(now.said && t.labelled()) {
		return "the ticket is not closed any more", nil
	}
	if !now.said {
		if _, err := a.CommentIssue(ctx, now.ID, e.Comment); err != nil {
			return "", err
		}
	}
	return "", a.TransitionIssue(ctx, now.ID, t.status["review"])
}

// Closable asks Jira for the names of its statuses. The adapter of Linear refuses an unknown one
// whenever it starts, and the others make a label when they need it.
func (t *tracker) Closable(ctx context.Context) error {
	if t.conn.Type != "jira" {
		return nil
	}
	var kinds []struct{ Statuses []struct{ Name string } }
	if err := t.read(ctx, t.endpoint+"/rest/api/"+t.jiraVersion()+"/project/"+url.PathEscape(t.project)+"/statuses", &kinds); err != nil {
		return fmt.Errorf("cannot read the statuses of %s: %w", t.project, err)
	}
	var have []string
	for _, k := range kinds {
		for _, s := range k.Statuses {
			if strings.EqualFold(s.Name, t.status["done"]) {
				return nil
			}
			if !slices.Contains(have, s.Name) {
				have = append(have, s.Name)
			}
		}
	}
	return fmt.Errorf("%s has no status %q, only %s: name the right one in statuses.done of the connection, or set close_ticket: false in the route", t.project, t.status["done"], strings.Join(have, ", "))
}

// address is where the API has the ticket.
func (t *tracker) address(id string) string {
	id = url.PathEscape(id)
	switch t.conn.Type {
	case "github":
		return t.endpoint + "/repos/" + t.project + "/issues/" + id
	case "gitea":
		return t.endpoint + "/api/v1/repos/" + t.project + "/issues/" + id
	case "gitlab":
		return t.endpoint + "/api/v4/projects/" + url.PathEscape(t.project) + "/issues/" + id
	}
	return t.endpoint + "/rest/api/" + t.jiraVersion() + "/issue/" + id
}

func (t *tracker) read(ctx context.Context, address string, out any) error {
	auth := t.auth()
	if t.conn.Type == "gitea" {
		auth = "token " + t.token
	}
	b, err := fetch(ctx, "GET", address, auth, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// reopened says whether somebody opened the ticket again after the merge. On Jira that is any change of
// the status, except those that the factory made itself at the end of the job. A full page counts as yes: a
// ticket that stays open by mistake is closed with one click, and the other mistake is not seen.
// ponytail: Linear is not asked, because the query needs a real server to test it on. There a ticket
// counts as opened again when it is in another status than "review". The guide says so.
func (t *tracker) reopened(ctx context.Context, id string, e ports.Ended) (bool, error) {
	const most = 50
	since := e.Since
	var times []string
	switch t.conn.Type {
	case "github":
		var a struct {
			Data struct {
				Repository *struct {
					Issue *struct {
						TimelineItems struct{ Nodes []struct{ CreatedAt string } }
					}
				}
			}
			Errors []struct{ Message string }
		}
		owner, name, _ := strings.Cut(t.project, "/")
		number, err := strconv.Atoi(id)
		if err != nil {
			return false, err
		}
		body, _ := json.Marshal(map[string]any{"variables": map[string]any{"owner": owner, "name": name, "number": number},
			"query": `query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) { issue(number: $number) {
				timelineItems(last: 1, itemTypes: REOPENED_EVENT) { nodes { ... on ReopenedEvent { createdAt } } } } } }`})
		b, err := fetch(ctx, "POST", strings.TrimSuffix(t.endpoint, "/v3")+"/graphql", t.auth(), body)
		if err == nil {
			err = json.Unmarshal(b, &a)
		}
		if err != nil {
			return false, err
		}
		if len(a.Errors) > 0 {
			return false, errors.New(a.Errors[0].Message)
		}
		if a.Data.Repository == nil || a.Data.Repository.Issue == nil {
			return false, errors.New("the tracker does not show the ticket")
		}
		for _, n := range a.Data.Repository.Issue.TimelineItems.Nodes {
			times = append(times, n.CreatedAt)
		}
	case "gitlab":
		var a []struct {
			State     string
			CreatedAt string `json:"created_at"`
		}
		if err := t.read(ctx, fmt.Sprintf("%s/resource_state_events?per_page=%d", t.address(id), most), &a); err != nil || len(a) == most {
			return true, err
		}
		for _, x := range a {
			if x.State == "reopened" {
				times = append(times, x.CreatedAt)
			}
		}
	case "gitea":
		var a []struct {
			Type      string
			CreatedAt string `json:"created_at"`
		}
		if err := t.read(ctx, fmt.Sprintf("%s/timeline?limit=%d&since=%s", t.address(id), most, url.QueryEscape(since.UTC().Format(time.RFC3339))), &a); err != nil || len(a) == most {
			return true, err
		}
		for _, x := range a {
			if x.Type == "reopen" {
				times = append(times, x.CreatedAt)
			}
		}
	case "jira":
		var a struct {
			Changelog struct {
				Histories []struct {
					Created string
					Items   []struct{ Field string }
				}
			}
		}
		if err := t.read(ctx, t.address(id)+"?fields=status&expand=changelog", &a); err != nil {
			return true, err
		}
		if since.Before(e.Moved) {
			since = e.Moved
		}
		for _, h := range a.Changelog.Histories {
			for _, i := range h.Items {
				if i.Field == "status" {
					times = append(times, h.Created)
				}
			}
		}
	}
	return slices.ContainsFunc(times, func(text string) bool {
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			at, err = time.Parse("2006-01-02T15:04:05.999-0700", text)
		}
		return err != nil || at.After(since)
	}), nil
}
