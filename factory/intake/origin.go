package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// written is what a tracker says about the text of a ticket.
type written struct {
	title, body, author string
	labeled             time.Time      // when the last label came that the route needs
	set                 map[string]set // by label, in small letters
	edits               []edit
}

// set is the last time that somebody set a label.
type set struct {
	at time.Time
	by []string // more than one only when a tracker gives them the same second
}

type edit struct {
	by string // empty: the tracker does not say
	at time.Time
}

const fullPage = 100 // of one answer; a ticket with more changes than that is not followed

// origin says who wrote the text of the ticket and whether it is the one that stood there when the label
// was set. It never fails: what cannot be read is a reason why nobody can vouch for the text.
func (t *tracker) origin(ctx context.Context, id string, read contract.Ticket) *contract.Origin {
	o := &contract.Origin{Server: t.accounts(), Text: contract.TextHash(read.Title, read.Body)}
	var w written
	var err error
	switch t.conn.Type {
	case "github":
		w, err = t.writtenOnGitHub(ctx, id)
	case "gitlab":
		w, err = t.writtenOnGitLab(ctx, id)
	case "gitea":
		w, err = t.writtenOnGitea(ctx, id)
	default:
		err = fmt.Errorf("%s does not know who may write to the repo", t.conn.Type)
	}
	o.People, o.Labeled = []string{w.author}, w.labeled
	var people []string
	for _, e := range w.edits {
		people = append(people, e.by)
	}
	missing := ""
	for _, l := range t.needed() { // whoever sets one of them starts work that ends on the main branch
		s, ok := w.set[strings.ToLower(l)]
		if people = append(people, s.by...); !ok && missing == "" {
			missing = l
		}
	}
	for _, p := range people {
		if !slices.Contains(o.People, p) {
			o.People = append(o.People, p)
		}
	}
	late := func(e edit) bool { return !e.at.Before(w.labeled) } // the same second is too late: the clock says no more
	switch {
	case err != nil:
		o.Why = err.Error()
	case slices.Contains(o.People, ""):
		o.Why = "the tracker does not name everybody who wrote the text or set the label"
	case missing != "":
		o.Why = fmt.Sprintf("the tracker does not say when the label %s was set", missing)
	case slices.ContainsFunc(w.edits, late):
		o.Why = "the text of the ticket was changed after the label was set"
	case contract.TextHash(w.title, w.body) != o.Text:
		o.Why = "the text of the ticket changed while the job read it"
	}
	return o
}

// TextNow is the hash of the text that the ticket has at this moment.
func (t *tracker) TextNow(ctx context.Context, ticket contract.Ticket) (string, error) {
	id, err := t.number(ticket.Key)
	if err != nil {
		return "", err
	}
	if !t.labelled() {
		return "", fmt.Errorf("%s is not asked", t.conn.Type)
	}
	var now struct{ Title, Body, Description string }
	if err := t.read(ctx, t.address(id), &now); err != nil {
		return "", err
	}
	return contract.TextHash(now.Title, now.Body+now.Description), nil // GitLab has the second one, the others the first
}

// accounts is the address of the server whose logins the ticket names.
func (t *tracker) accounts() string {
	public := map[string]string{"github": "https://github.com", "gitlab": "https://gitlab.com"}
	return cmp.Or(strings.TrimRight(t.conn.URL, "/"), public[t.conn.Type])
}

func (t *tracker) writtenOnGitHub(ctx context.Context, id string) (w written, err error) {
	type event struct {
		CreatedAt, EditedAt time.Time
		Editor, Actor       *person
		Label               struct{ Name string }
	}
	type events struct {
		TotalCount int
		Nodes      []event
	}
	var a struct {
		Data struct {
			Repository *struct {
				Issue *struct {
					Title, Body            string
					CreatedAt              time.Time
					Author                 *person
					Edits, Renames, Labels events
				}
			}
		}
		Errors []struct{ Message string }
	}
	number, err := strconv.Atoi(id)
	if err != nil {
		return w, err
	}
	owner, name, _ := strings.Cut(t.project, "/")
	body, _ := json.Marshal(map[string]any{"variables": map[string]any{"owner": owner, "name": name, "number": number, "most": fullPage},
		"query": `query($owner: String!, $name: String!, $number: Int!, $most: Int!) { repository(owner: $owner, name: $name) { issue(number: $number) {
			title body createdAt author { login }
			edits: userContentEdits(first: $most) { totalCount nodes { editedAt editor { login } } }
			renames: timelineItems(first: $most, itemTypes: RENAMED_TITLE_EVENT) { totalCount nodes { ... on RenamedTitleEvent { createdAt actor { login } } } }
			labels: timelineItems(last: $most, itemTypes: LABELED_EVENT) { totalCount nodes { ... on LabeledEvent { createdAt actor { login } label { name } } } } } } }`})
	b, err := fetch(ctx, "POST", strings.TrimSuffix(t.endpoint, "/v3")+"/graphql", t.auth(), body)
	if err != nil {
		return w, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return w, err
	}
	if len(a.Errors) > 0 {
		return w, errors.New(a.Errors[0].Message)
	}
	if a.Data.Repository == nil || a.Data.Repository.Issue == nil {
		return w, errors.New("the tracker does not show the ticket")
	}
	i := a.Data.Repository.Issue
	w = written{title: i.Title, body: i.Body, author: named(i.Author)}
	if i.Edits.TotalCount > len(i.Edits.Nodes) || i.Renames.TotalCount > len(i.Renames.Nodes) {
		return w, errors.New("the ticket was changed too often to follow it")
	}
	for _, e := range i.Edits.Nodes {
		if e.EditedAt.After(i.CreatedAt) { // the first entry is the text as the author wrote it
			w.edits = append(w.edits, edit{named(e.Editor), e.EditedAt})
		}
	}
	for _, e := range i.Renames.Nodes {
		w.edits = append(w.edits, edit{named(e.Actor), e.CreatedAt})
	}
	for _, e := range i.Labels.Nodes {
		w.label(t, e.Label.Name, e.CreatedAt, e.Actor)
	}
	return w, nil
}

func (t *tracker) writtenOnGitLab(ctx context.Context, id string) (w written, err error) {
	var i struct {
		Title, Description string
		Author             *person
	}
	// The ticket comes first: a change after this answer is in the notes, which come after it.
	if err := t.read(ctx, t.address(id), &i); err != nil {
		return w, err
	}
	w = written{title: i.Title, body: i.Description, author: named(i.Author)}
	var events []struct {
		Action    string
		User      *person
		CreatedAt time.Time `json:"created_at"`
		Label     *struct{ Name string }
	}
	if err := t.read(ctx, fmt.Sprintf("%s/resource_label_events?per_page=%d", t.address(id), fullPage), &events); err != nil {
		return w, err
	}
	var notes []struct {
		System    bool
		Body      string
		Author    *person
		CreatedAt time.Time `json:"created_at"`
	}
	if err := t.read(ctx, fmt.Sprintf("%s/notes?per_page=%d", t.address(id), fullPage), &notes); err != nil {
		return w, err
	}
	if len(events) >= fullPage || len(notes) >= fullPage {
		return w, errors.New("the ticket has too much history to follow it")
	}
	for _, s := range events {
		if s.Action == "add" && s.Label != nil {
			w.label(t, s.Label.Name, s.CreatedAt, s.User)
		}
	}
	for _, n := range notes { // a tick in a list of the text is a change of the text too
		if n.System && slices.ContainsFunc([]string{"changed the description", "changed title", "marked the "}, func(p string) bool { return strings.HasPrefix(n.Body, p) }) {
			w.edits = append(w.edits, edit{named(n.Author), n.CreatedAt})
		}
	}
	return w, nil
}

// writtenOnGitea has to conclude what the API does not say. Nothing at all happened to a ticket since the
// label when its last change is not newer. Who changed the text before that stays unknown, so it has to be
// certain that only people who may write to the repo could do it.
func (t *tracker) writtenOnGitea(ctx context.Context, id string) (w written, err error) {
	for _, r := range t.repos {
		if !strings.EqualFold(r, t.project) {
			return w, fmt.Errorf("Gitea does not say who changed a ticket, and the tickets are in another repo than %s", r)
		}
	}
	for page := 1; ; page++ {
		var events []struct {
			Type, Body string
			User       *person
			Label      *struct{ Name string }
			CreatedAt  time.Time `json:"created_at"`
		}
		if err := t.read(ctx, fmt.Sprintf("%s/timeline?limit=50&page=%d", t.address(id), page), &events); err != nil {
			return w, err
		}
		for _, e := range events {
			switch {
			case e.Type == "label" && e.Body == "1" && e.Label != nil: // without the 1 it was taken away
				w.label(t, e.Label.Name, e.CreatedAt, e.User)
			case e.Type == "change_title":
				w.edits = append(w.edits, edit{named(e.User), e.CreatedAt})
			}
		}
		if len(events) == 0 {
			break
		} else if page == 20 {
			return w, errors.New("the ticket has too much history to follow it")
		}
	}
	// The ticket comes last, so that no change can hide between the two answers.
	var i struct {
		Title, Body string
		User        *person
		UpdatedAt   time.Time `json:"updated_at"`
	}
	if err := t.read(ctx, t.address(id), &i); err != nil {
		return w, err
	}
	w.title, w.body, w.author = i.Title, i.Body, named(i.User)
	if !w.labeled.IsZero() && i.UpdatedAt.After(w.labeled) {
		return w, errors.New("something happened to the ticket after the label was set, and Gitea does not say whether it was a change of the text")
	}
	return w, t.onlyWritersEdit(ctx)
}

// onlyWritersEdit fails when somebody can change the tickets of the repo without the right to write code.
// A team of an organization can have that; for everybody else Gitea has one right for the whole repo.
func (t *tracker) onlyWritersEdit(ctx context.Context) error {
	var teams []struct {
		Name  string
		Units map[string]string `json:"units_map"`
	}
	err := t.read(ctx, t.endpoint+"/api/v1/repos/"+t.project+"/teams", &teams)
	if err != nil && strings.HasPrefix(err.Error(), "405 ") {
		return nil // Gitea's answer when a person owns the repo, who has no teams
	} else if err != nil {
		return err
	}
	may := func(right string) bool { return slices.Contains([]string{"write", "admin", "owner"}, right) }
	for _, team := range teams {
		if team.Units == nil {
			return fmt.Errorf("this Gitea does not say what the team %s may do", team.Name)
		}
		if may(team.Units["repo.issues"]) && !may(team.Units["repo.code"]) {
			return fmt.Errorf("the team %s may change tickets but not the code, and Gitea does not say who changed this one", team.Name)
		}
	}
	return nil
}

// needed are the labels that a ticket must have before the route takes it. The last one starts the work.
func (t *tracker) needed() []string { return append([]string{t.status["todo"]}, t.labels...) }

// label remembers the last time that each label of the route was set.
func (w *written) label(t *tracker, name string, at time.Time, by *person) {
	name = strings.ToLower(name)
	if !slices.ContainsFunc(t.needed(), func(l string) bool { return strings.EqualFold(l, name) }) || at.Before(w.set[name].at) {
		return
	}
	s := set{at: at, by: []string{named(by)}}
	if at.Equal(w.set[name].at) {
		s.by = append(s.by, w.set[name].by...)
	}
	if w.set == nil {
		w.set = map[string]set{}
	}
	if w.set[name] = s; at.After(w.labeled) {
		w.labeled = at
	}
}

func named(p *person) string {
	if p == nil {
		return ""
	}
	return cmp.Or(p.Login, p.Username) // an address or a full name is no login
}
