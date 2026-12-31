package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

// opened is an issue in the words of GitHub, GitLab and Gitea.
type opened struct {
	Number      int
	IID         int    // GitLab: the number in its project
	URL         string `json:"html_url"`
	WebURL      string `json:"web_url"` // GitLab
	Body        string
	Description string // GitLab
	Labels      []json.RawMessage
	PullRequest json.RawMessage `json:"pull_request"` // GitHub lists requests as issues
}

func (o opened) link() string { return o.WebURL + o.URL } // a server sends one of them

func (o opened) labels() (out []string) {
	for _, raw := range o.Labels {
		var x struct{ Name string }
		if json.Unmarshal(raw, &x) != nil {
			json.Unmarshal(raw, &x.Name) // GitLab sends names only
		}
		out = append(out, x.Name)
	}
	return out
}

// Open writes a ticket that this route takes. When one of ours with the same first line is there, for
// example because the call before was cut off, it returns that one.
func (t *tracker) Open(ctx context.Context, title, body string) (string, error) {
	if !t.labelled() {
		return "", fmt.Errorf("%w: the factory writes tickets on GitHub, GitLab and Gitea only", ports.ErrNoTicket)
	}
	if t.query != "" {
		return "", fmt.Errorf("%w: the project picks its tickets with a query, and nobody can tell whether a new one would fit", ports.ErrNoTicket)
	}
	list := strings.TrimSuffix(t.address("1"), "/1") // the place of all issues
	recent := map[string]string{"github": "?state=all&sort=created&direction=desc&per_page=100", "gitlab": "?order_by=created_at&sort=desc&per_page=100", "gitea": "?type=issues&state=all&limit=50"}[t.conn.Type]
	var all []opened
	if err := t.read(ctx, list+recent, &all); err != nil {
		return "", err
	}
	mark, _, _ := strings.Cut(body, "\n")
	for _, o := range all {
		first, _, _ := strings.Cut(o.Body+o.Description, "\n")
		// Anybody can write an issue in a public repo, but only people with rights can label it.
		ours := slices.ContainsFunc(o.labels(), func(l string) bool {
			return slices.ContainsFunc([]string{"todo", "review", "done"}, func(s string) bool { return strings.EqualFold(l, t.status[s]) })
		})
		if strings.TrimSpace(first) == mark && ours && (len(o.PullRequest) == 0 || string(o.PullRequest) == "null") {
			return o.link(), nil
		}
	}
	made, err := t.write(ctx, title, body, true)
	if err == nil {
		err = t.unlabelled(made)
	}
	if err != nil {
		return "", err
	}
	return made.link(), nil
}

// write makes a ticket. Only with start it asks for the labels with which a job takes it.
func (t *tracker) write(ctx context.Context, title, body string, start bool) (made opened, err error) {
	in := map[string]any{"title": title, "body": body}
	if t.conn.Type == "gitlab" {
		in = map[string]any{"title": title, "description": body}
	}
	if start {
		switch t.conn.Type {
		case "github":
			in["labels"] = t.needed()
		case "gitlab":
			in["labels"] = strings.Join(t.needed(), ",")
		case "gitea":
			ids, err := t.labelIDs(ctx)
			if err != nil {
				return made, err
			}
			in["labels"] = ids
		}
	}
	err = t.create(ctx, strings.TrimSuffix(t.address("1"), "/1"), in, &made)
	return made, err
}

// unlabelled is the error for a new ticket that no job takes. GitHub leaves out the labels of an account that
// may not set them.
func (t *tracker) unlabelled(made opened) error {
	have := made.labels()
	for _, want := range t.needed() {
		if !slices.ContainsFunc(have, func(l string) bool { return strings.EqualFold(l, want) }) {
			return fmt.Errorf("%w: %s got no label %q, so no job takes it. Does the account of the token have write access?", ports.ErrNoTicket, made.link(), want)
		}
	}
	return nil
}

// labelIDs returns the numbers of the labels that a ticket of this route needs, which Gitea asks for.
func (t *tracker) labelIDs(ctx context.Context) (ids []int64, err error) {
	have := map[string]int64{}
	for page := 1; page <= 100; page++ {
		var list []struct {
			ID   int64
			Name string
		}
		if err := t.read(ctx, fmt.Sprintf("%s/api/v1/repos/%s/labels?limit=50&page=%d", t.endpoint, t.project, page), &list); err != nil {
			return nil, err
		}
		if len(list) == 0 {
			break
		}
		for _, l := range list {
			have[strings.ToLower(l.Name)] = l.ID
		}
	}
	for _, l := range t.needed() {
		id, ok := have[strings.ToLower(l)]
		if !ok {
			return nil, fmt.Errorf("%w: %s has no label %q", ports.ErrNoTicket, t.project, l)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// create sends one call and never a second one, because the first may have worked.
func (t *tracker) create(ctx context.Context, address string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return err
	}
	auth := t.auth()
	if t.conn.Type == "gitea" {
		auth = "token " + t.token
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err
		}
		return fmt.Errorf("cannot write the ticket: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusCreated {
		return json.Unmarshal(b, out)
	}
	err = fmt.Errorf("cannot write the ticket: %s", resp.Status)
	if busy, _ := ports.Busy(resp, b, 0); !busy && resp.StatusCode/100 == 4 {
		err = fmt.Errorf("%w: %w", ports.ErrNoTicket, err)
	}
	return err
}
