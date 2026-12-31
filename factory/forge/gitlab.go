package forge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

type gitlab struct{ *client }

type mergeRequest struct {
	IID          int       `json:"iid"`
	URL          string    `json:"web_url"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	State        string    `json:"state"` // opened, closed, merged, locked
	SHA          string    `json:"sha"`
	Draft        bool      `json:"draft"`
	MergeStatus  string    `json:"detailed_merge_status"`
	Source       int       `json:"source_project_id"`
	Target       int       `json:"target_project_id"`
	HeadPipeline *pipeline `json:"head_pipeline"`
	Conflicts    bool      `json:"has_conflicts"`
	MergedAt     time.Time `json:"merged_at"`
	Branch       string    `json:"target_branch"`
	From         string    `json:"source_branch"`
	Author       *struct {
		Username string `json:"username"`
	} `json:"author"`
	MergeUser *struct {
		Username string `json:"username"`
	} `json:"merge_user"`
	MergeSHA  string `json:"merge_commit_sha"`
	SquashSHA string `json:"squash_commit_sha"`
	Refs      struct {
		Base string `json:"base_sha"`
	} `json:"diff_refs"`
}

type pipeline struct {
	ID     int    `json:"id"`
	SHA    string `json:"sha"`
	Ref    string `json:"ref"`
	Status string `json:"status"`
	URL    string `json:"web_url"`
}

func (m mergeRequest) request() request {
	r := request{Request: ports.Request{ID: strconv.Itoa(m.IID), URL: m.URL, Head: m.SHA}, state: m.State, body: m.Description, title: m.Title, branch: m.From, draft: m.Draft, raw: m, base: m.Branch,
		settled: !slices.Contains([]string{"preparing", "unchecked", "checking", "approvals_syncing"}, m.MergeStatus)}
	// Without a merge commit it is the squashed one, and after a fast-forward the head itself.
	r.landing = ports.Landing{Commit: cmp.Or(m.MergeSHA, m.SquashSHA, m.SHA), Base: m.Refs.Base, At: m.MergedAt}
	r.conflict = m.Conflicts
	if m.MergeUser != nil {
		r.by = m.MergeUser.Username
	}
	if m.Author != nil {
		r.author = m.Author.Username
	}
	if m.MergeStatus != "mergeable" {
		r.barred = fmt.Sprintf("the rules of the project do not allow the merge now, GitLab calls it %q", m.MergeStatus)
	}
	if m.State == "opened" || m.State == "locked" { // locked: a merge is running
		r.state = "open"
	}
	return r
}

func (g gitlab) path() string { return "/-/merge_requests/" }

func (g gitlab) comments(repo, id string) (string, bool) {
	return project(repo) + "/merge_requests/" + id + "/notes", true
}

// project is the address of a repo in the API. Groups can be nested, so the slashes are escaped.
func project(repo string) string { return "/projects/" + url.PathEscape(repo) }

func (g gitlab) Base(ctx context.Context, repo string) (string, error) {
	type access struct {
		Level int `json:"access_level"`
	}
	var p struct {
		DefaultBranch string `json:"default_branch"`
		Permissions   struct {
			Project *access `json:"project_access"`
			Group   *access `json:"group_access"`
		} `json:"permissions"`
	}
	if err := g.do(ctx, "GET", project(repo), nil, &p); err != nil {
		return "", err
	}
	level := 0
	for _, a := range []*access{p.Permissions.Project, p.Permissions.Group} {
		if a != nil {
			level = max(level, a.Level)
		}
	}
	if level < 30 { // Developer
		return "", fmt.Errorf("the token may not push to %s: it needs the role Developer", repo)
	}
	return p.DefaultBranch, nil
}

func (g gitlab) find(ctx context.Context, repo, _, branch string) ([]request, error) {
	all, err := pages[mergeRequest](ctx, g.client, project(repo)+"/merge_requests?state=all&order_by=created_at&sort=desc&source_branch="+
		url.QueryEscape(branch))
	if err != nil {
		return nil, err
	}
	var out []request
	for _, m := range all {
		if m.Source == m.Target {
			// The list can show an old commit for minutes, so read the request itself.
			r, err := g.get(ctx, repo, strconv.Itoa(m.IID))
			if err != nil {
				return nil, err
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (g gitlab) opened(ctx context.Context, repo string) ([]request, error) {
	all, err := pages[mergeRequest](ctx, g.client, project(repo)+"/merge_requests?state=opened")
	var out []request
	for _, m := range all {
		if m.Source == m.Target {
			out = append(out, m.request())
		}
	}
	return out, err
}

func (g gitlab) open(ctx context.Context, in ports.OpenIn) (request, error) {
	var m mergeRequest
	if in.Draft {
		in.Title = "Draft: " + in.Title
	}
	err := g.do(ctx, "POST", project(in.Repo)+"/merge_requests", map[string]any{"source_branch": in.Branch, "target_branch": in.Base,
		"title": in.Title, "description": in.Body, "remove_source_branch": true}, &m)
	return m.request(), err
}

func (g gitlab) get(ctx context.Context, repo, id string) (request, error) {
	var m mergeRequest
	err := g.do(ctx, "GET", project(repo)+"/merge_requests/"+id, nil, &m)
	return m.request(), err
}

// commit returns the newest pipeline that a commit has on the default branch, in the form that ci
// reads. After a fast-forward the same commit has the pipelines of the request too.
func (g gitlab) commit(ctx context.Context, repo, sha string) (request, string, error) {
	link := g.web + "/" + repo + "/-/commit/" + sha
	r := request{Request: ports.Request{Head: sha}, settled: true, raw: mergeRequest{}}
	var p struct {
		DefaultBranch string `json:"default_branch"`
	}
	// The list of pipelines is empty for an unknown commit, so ask for the commit as well.
	err := g.do(ctx, "GET", project(repo)+"/repository/commits/"+sha, nil, nil)
	if err == nil {
		err = g.do(ctx, "GET", project(repo), nil, &p)
	}
	if err != nil {
		return r, link, err
	}
	all, err := pages[pipeline](ctx, g.client, project(repo)+"/pipelines?sha="+sha+"&ref="+url.QueryEscape(p.DefaultBranch))
	for _, x := range all { // newest first
		if x.Ref == p.DefaultBranch {
			r.raw, link = mergeRequest{HeadPipeline: &x}, cmp.Or(x.URL, link)
			break
		}
	}
	return r, link, err
}

func (g gitlab) ci(ctx context.Context, repo string, r request) (string, string, []string, error) {
	names := []string{"pipeline"} // the file of this commit decides which jobs it has
	mr := r.raw.(mergeRequest)
	p := mr.HeadPipeline
	switch {
	case p == nil && r.settled && mr.MergeStatus != "ci_still_running" && mr.MergeStatus != "ci_must_pass":
		return "none", "", nil, nil
	case p == nil:
		return "pending", "", nil, nil
	case p.SHA != r.Head: // the pipeline of an older push, or of this head merged into the target
		var c struct {
			Parents []string `json:"parent_ids"`
		}
		err := g.do(ctx, "GET", project(repo)+"/repository/commits/"+url.PathEscape(p.SHA), nil, &c)
		if err != nil && !errors.Is(err, ports.ErrNotFound) {
			return "", "", nil, err
		}
		if len(c.Parents) != 2 || c.Parents[1] != r.Head {
			return "pending", "", nil, nil
		}
	}
	switch p.Status {
	case "success":
		return "passed", "", names, nil
	case "canceled", "skipped":
		return "canceled", "pipeline " + p.Status + "\n", names, nil
	case "failed":
	default:
		return "pending", "", names, nil
	}
	jobs, err := pages[struct {
		ID   int
		Name string
	}](ctx, g.client, fmt.Sprintf("%s/pipelines/%d/jobs?scope[]=failed", project(repo), p.ID))
	if err != nil {
		return "", "", nil, err
	}
	log := "pipeline " + p.Status + "\n"
	for _, j := range jobs[:min(len(jobs), 5)] {
		b, err := g.raw(ctx, "GET", fmt.Sprintf("%s/jobs/%d/trace", project(repo), j.ID), nil)
		if err != nil && !errors.Is(err, ports.ErrNotFound) {
			return "", "", nil, err
		}
		log += "job " + j.Name + ":\n" + tail(g.clean(string(b)), 4<<10) + "\n"
	}
	return "failed", tail(log, 16<<10), names, nil
}

// approvals ignores an approval from before the last push. The free edition keeps those, so the
// time of the newest version decides.
func (g gitlab) reviews(ctx context.Context, repo string, r request) ([]string, []string, error) {
	asked, err := pages[struct {
		User  *struct{ Username string }
		State string // versions before 17 do not send it
	}](ctx, g.client, project(repo)+"/merge_requests/"+r.ID+"/reviewers")
	if err != nil && !errors.Is(err, ports.ErrNotFound) {
		return nil, nil, err
	}
	against := map[string]bool{}
	if err != nil { // the other answers of the request count all the same, so only a merge without a person stops here
		against["nobody knows whether anybody"] = true
	}
	for _, a := range asked {
		name := nobody
		if a.User != nil && a.User.Username != "" {
			name = a.User.Username
		}
		switch a.State {
		case "requested_changes":
			against[name] = true
		case "":
			against["nobody knows whether "+name] = true
		}
	}
	approved, err := g.approvals(ctx, repo, r)
	return approved, yes(against), err
}

func (g gitlab) mayWrite(ctx context.Context, repo, login string) (bool, error) {
	members, err := pages[struct {
		Username string
		State    string
		Level    int `json:"access_level"`
	}](ctx, g.client, project(repo)+"/members/all?query="+url.QueryEscape(login))
	for _, m := range members {
		if strings.EqualFold(m.Username, login) && m.State == "active" && m.Level >= 30 {
			return true, err
		}
	}
	return false, err
}

func (g gitlab) approve(ctx context.Context, c *client, repo string, r request) error {
	return c.do(ctx, "POST", project(repo)+"/merge_requests/"+r.ID+"/approve", map[string]string{"sha": r.Head}, nil)
}

func (g gitlab) approvals(ctx context.Context, repo string, r request) ([]string, error) {
	mr := project(repo) + "/merge_requests/" + r.ID
	var a struct {
		ApprovedBy []struct {
			User struct {
				ID       int
				Username string
			}
			ApprovedAt time.Time `json:"approved_at"`
		} `json:"approved_by"`
	}
	if err := g.do(ctx, "GET", mr+"/approvals", nil, &a); err != nil || len(a.ApprovedBy) == 0 {
		return nil, err
	}
	versions, err := pages[struct {
		Head    string    `json:"head_commit_sha"`
		Created time.Time `json:"created_at"`
	}](ctx, g.client, mr+"/versions")
	if err != nil {
		return nil, err
	}
	if len(versions) == 0 || versions[0].Head != r.Head { // newest first
		return nil, nil
	}
	// A push to the target branch makes a new version with the same head. The first one counts.
	since := versions[0].Created
	for _, v := range versions {
		if v.Head != r.Head {
			break
		}
		since = v.Created
	}
	ok := map[string]bool{}
	for _, x := range a.ApprovedBy {
		var member struct {
			Level int    `json:"access_level"`
			State string `json:"state"` // a blocked person stays a member
		}
		err := g.do(ctx, "GET", fmt.Sprintf("%s/members/all/%d", project(repo), x.User.ID), nil, &member)
		if err != nil && !errors.Is(err, ports.ErrNotFound) {
			return nil, err
		}
		ok[x.User.Username] = member.Level >= 30 && member.State == "active" && x.ApprovedAt.After(since)
	}
	return yes(ok), nil
}

func (g gitlab) merge(ctx context.Context, repo, id, head string) error {
	var m mergeRequest
	if err := g.do(ctx, "PUT", project(repo)+"/merge_requests/"+id+"/merge", map[string]any{"sha": head}, &m); err != nil {
		return err
	}
	if m.State != "merged" {
		return ports.Refused(fmt.Errorf("the request is %s after the merge call", m.State))
	}
	return nil
}
