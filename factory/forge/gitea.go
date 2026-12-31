package forge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

type gitea struct{ *client }

type giteaPull struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	Merged bool   `json:"merged"`

	Mergeable *bool `json:"mergeable"` // false for a draft too
	MergedBy  *struct {
		Login string `json:"login"`
	} `json:"merged_by"`

	User *struct {
		Login string `json:"login"`
	} `json:"user"`

	MergedAt  time.Time `json:"merged_at"`
	MergeSHA  string    `json:"merge_commit_sha"`
	MergeBase string    `json:"merge_base"`
	Head      struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo int64  `json:"repo_id"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo int64  `json:"repo_id"`
	} `json:"base"`
}

func (p giteaPull) request() request {
	r := request{Request: ports.Request{ID: strconv.Itoa(p.Number), URL: p.URL, Head: p.Head.SHA}, state: p.State, body: p.Body, title: p.Title, branch: p.Head.Ref, draft: p.Draft, settled: true, base: p.Base.Ref}
	r.landing = ports.Landing{Commit: p.MergeSHA, Base: p.MergeBase, At: p.MergedAt}
	r.conflict = p.Mergeable != nil && !*p.Mergeable && !p.Draft
	if p.MergedBy != nil {
		r.by = p.MergedBy.Login
	}
	if p.User != nil {
		r.author = p.User.Login
	}
	if p.Merged {
		r.state = "merged"
	}
	return r
}

func (g gitea) path() string { return "/pulls/" }

// comments has no pages: Gitea answers with the whole list, whatever page somebody asks for.
func (g gitea) comments(repo, id string) (string, bool) {
	return "/repos/" + repo + "/issues/" + id + "/comments", false
}

type giteaRepo struct {
	DefaultBranch string `json:"default_branch"`
	Permissions   struct {
		Push bool `json:"push"`
	} `json:"permissions"`
	Merge  bool `json:"allow_merge_commits"`
	Squash bool `json:"allow_squash_merge"`
	Rebase bool `json:"allow_rebase"`
}

func (g gitea) Base(ctx context.Context, repo string) (string, error) {
	var r giteaRepo
	if err := g.do(ctx, "GET", "/repos/"+repo, nil, &r); err != nil {
		return "", err
	}
	if !r.Permissions.Push {
		return "", fmt.Errorf("the token may not push to %s", repo)
	}
	return r.DefaultBranch, nil
}

// find asks for the branch by name. Without "user:" in front Gitea looks in the repo itself, so
// requests from forks do not appear. It returns merged and closed ones too. An open request can have
// another base, the default branch of an earlier day, so the open ones are searched by their branch.
func (g gitea) find(ctx context.Context, repo, base, branch string) ([]request, error) {
	var p giteaPull
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+url.PathEscape(base)+"/"+url.PathEscape(branch), nil, &p)
	if !errors.Is(err, ports.ErrNotFound) {
		return []request{p.request()}, err
	}
	open, err := pages[giteaPull](ctx, g.client, "/repos/"+repo+"/pulls?state=open")
	for _, p := range open {
		if p.Head.Ref == branch && p.Head.Repo == p.Base.Repo {
			return []request{p.request()}, err
		}
	}
	return nil, err
}

func (g gitea) opened(ctx context.Context, repo string) ([]request, error) {
	all, err := pages[giteaPull](ctx, g.client, "/repos/"+repo+"/pulls?state=open")
	var out []request
	for _, p := range all {
		if p.Head.Repo == p.Base.Repo {
			out = append(out, p.request())
		}
	}
	return out, err
}

func (g gitea) open(ctx context.Context, in ports.OpenIn) (request, error) {
	var p giteaPull
	if in.Draft {
		in.Title = "WIP: " + in.Title
	}
	err := g.do(ctx, "POST", "/repos/"+in.Repo+"/pulls",
		map[string]string{"base": in.Base, "head": in.Branch, "title": in.Title, "body": in.Body}, &p)
	return p.request(), err
}

func (g gitea) get(ctx context.Context, repo, id string) (request, error) {
	var p giteaPull
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+id, nil, &p)
	return p.request(), err
}

func (g gitea) ci(ctx context.Context, repo string, r request) (string, string, []string, error) {
	var names []string
	// Gitea's own summary covers one page only, so every status is judged here.
	log, pending, canceled, passed := "", false, false, false
	for page := 1; ; page++ {
		if page > 100 {
			return "", "", nil, fmt.Errorf("commit %s has more than 100 pages of statuses", r.Head)
		}
		var s struct {
			Statuses []struct {
				Status, Context, Description string
			} `json:"statuses"`
		}
		if err := g.do(ctx, "GET", fmt.Sprintf("/repos/%s/commits/%s/status?limit=50&page=%d", repo, r.Head, page), nil, &s); err != nil {
			return "", "", nil, err
		}
		for _, x := range s.Statuses {
			names = append(names, x.Context)
			switch x.Status {
			case "success":
				passed = true
			case "skipped":
			case "pending", "running":
				pending = true
			default:
				if x.Description == "Has been cancelled" { // Gitea Actions has no status of its own for it
					canceled = true
					continue
				}
				log += x.Context + ": " + x.Status + " " + x.Description + "\n"
			}
		}
		if len(s.Statuses) == 0 {
			break
		}
	}
	return verdict(log, pending, canceled, passed), tail(g.clean(log), 16<<10), names, nil
}

// verdict sums up jobs. Skipped ones prove nothing.
func verdict(failures string, pending, canceled, passed bool) string {
	switch {
	case failures != "":
		return "failed"
	case pending:
		return "pending"
	case canceled:
		return "canceled"
	case passed:
		return "passed"
	}
	return "none"
}

func (g gitea) reviews(ctx context.Context, repo string, r request) ([]string, []string, error) {
	reviews, err := pages[struct {
		State     string
		Stale     bool
		Official  bool
		Dismissed bool
		CommitID  string `json:"commit_id"`
		User      *struct{ Login string }
	}](ctx, g.client, "/repos/"+repo+"/pulls/"+r.ID+"/reviews")
	if err != nil {
		return nil, nil, err
	}
	// "Official" was decided when the review was written, so ask who may write now.
	var writers []struct{ Login string }
	if err := g.do(ctx, "GET", "/repos/"+repo+"/assignees", nil, &writers); err != nil {
		return nil, nil, err
	}
	may := map[string]bool{}
	for _, w := range writers {
		may[w.Login] = true
	}
	last, against := map[string]bool{}, map[string]bool{}
	for _, v := range reviews { // oldest first
		switch name := somebody(v.User); v.State {
		case "REQUEST_CHANGES":
			against[name] = against[name] || !v.Dismissed
		case "APPROVED": // one that was dismissed takes nothing back
			against[name] = against[name] && (name == nobody || v.Dismissed)
		}
		if v.User != nil && (v.State == "APPROVED" || v.State == "REQUEST_CHANGES") {
			last[v.User.Login] = v.State == "APPROVED" && v.Official && !v.Stale && !v.Dismissed && v.CommitID == r.Head && may[v.User.Login]
		}
	}
	return yes(last), yes(against), nil
}

func (g gitea) mayWrite(ctx context.Context, repo, login string) (bool, error) {
	return g.writes(ctx, repo, login)
}

// approve cannot go around a rule either: Gitea counts the review only when this account may write.
func (g gitea) approve(ctx context.Context, c *client, repo string, r request) error {
	return c.do(ctx, "POST", "/repos/"+repo+"/pulls/"+r.ID+"/reviews", map[string]string{"commit_id": r.Head, "event": "APPROVED", "body": approving}, nil)
}

func yes(m map[string]bool) []string {
	var out []string
	for name, ok := range m {
		if ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (g gitea) merge(ctx context.Context, repo, id, head string) error {
	var r giteaRepo
	if err := g.do(ctx, "GET", "/repos/"+repo, nil, &r); err != nil {
		return err
	}
	style := "merge"
	switch {
	case r.Merge:
	case r.Squash:
		style = "squash"
	case r.Rebase:
		style = "rebase"
	}
	return g.do(ctx, "POST", "/repos/"+repo+"/pulls/"+id+"/merge", map[string]string{"Do": style, "head_commit_id": head}, nil)
}
