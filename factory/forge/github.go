package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

type github struct{ *client }

type githubPull struct {
	Number    int    `json:"number"`
	URL       string `json:"html_url"`
	Body      string `json:"body"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	MergedAt  string `json:"merged_at"`
	MergeSHA  string `json:"merge_commit_sha"`
	Mergeable *bool  `json:"mergeable"` // null while GitHub calculates
	MergedBy  *struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	Base struct {
		SHA string `json:"sha"` // the tip of the base branch, which need not be in the request
	} `json:"base"`
	Head struct {
		SHA  string `json:"sha"`
		Repo *struct {
			Name string `json:"full_name"`
		} `json:"repo"` // null when a fork was deleted
	} `json:"head"`
}

func (p githubPull) request() request {
	r := request{Request: ports.Request{ID: strconv.Itoa(p.Number), URL: p.URL, Head: p.Head.SHA}, state: p.State, body: p.Body, draft: p.Draft, settled: p.Mergeable != nil}
	r.landing.Commit, r.landing.Base = p.MergeSHA, p.Base.SHA
	r.conflict = p.Mergeable != nil && !*p.Mergeable
	if p.MergedBy != nil {
		r.by = p.MergedBy.Login
	}
	if p.MergedAt != "" {
		r.state = "merged"
		r.landing.At, _ = time.Parse(time.RFC3339, p.MergedAt)
	}
	return r
}

func (g github) path() string { return "/pull/" }

type githubRepo struct {
	DefaultBranch string `json:"default_branch"`
	Permissions   struct {
		Push bool `json:"push"`
	} `json:"permissions"`
	Merge  bool `json:"allow_merge_commit"`
	Squash bool `json:"allow_squash_merge"`
	Rebase bool `json:"allow_rebase_merge"`
}

func (g github) Base(ctx context.Context, repo string) (string, error) {
	var r githubRepo
	if err := g.do(ctx, "GET", "/repos/"+repo, nil, &r); err != nil {
		return "", err
	}
	if !r.Permissions.Push {
		return "", fmt.Errorf("the token may not push to %s", repo)
	}
	// Without this the first request is open before anybody hears that its CI cannot be read.
	err := g.do(ctx, "GET", "/repos/"+repo+"/commits/"+url.PathEscape(r.DefaultBranch)+"/check-runs?per_page=1", nil, nil)
	var h *httpError
	if errors.As(err, &h) && h.code == http.StatusForbidden {
		return "", fmt.Errorf("the token may not read the check runs of %s. No fine-grained token can: use a classic one with the scope repo, or one of a GitHub App: %w", repo, err)
	}
	return r.DefaultBranch, nil
}

func (g github) find(ctx context.Context, repo, _, branch string) ([]request, error) {
	owner, _, _ := strings.Cut(repo, "/") // owner:branch leaves out forks
	// Any base counts: the default branch may have changed, and somebody may have moved the request.
	all, err := pages[githubPull](ctx, g.client, "/repos/"+repo+"/pulls?state=all&sort=created&direction=desc&head="+
		url.QueryEscape(owner+":"+branch))
	var out []request
	for _, p := range all {
		// The owner can have a fork of its own repo.
		if p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.Name, repo) {
			out = append(out, p.request())
		}
	}
	return out, err
}

func (g github) open(ctx context.Context, in ports.OpenIn) (request, error) {
	var p githubPull
	err := g.do(ctx, "POST", "/repos/"+in.Repo+"/pulls",
		map[string]any{"base": in.Base, "head": in.Branch, "title": in.Title, "body": in.Body, "draft": in.Draft}, &p)
	return p.request(), err
}

func (g github) get(ctx context.Context, repo, id string) (request, error) {
	var p githubPull
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+id, nil, &p)
	return p.request(), err
}

// ci joins check runs (Actions and apps) with the older commit statuses.
func (g github) ci(ctx context.Context, repo string, r request) (string, string, error) {
	commit := "/repos/" + repo + "/commits/" + r.Head
	log, pending, canceled, passed := "", false, false, false
	for page := 1; ; page++ {
		var runs struct {
			CheckRuns []struct {
				Name, Status, Conclusion string
				Output                   struct{ Title, Summary string }
			} `json:"check_runs"`
		}
		if err := g.do(ctx, "GET", fmt.Sprintf("%s/check-runs?per_page=100&page=%d", commit, page), nil, &runs); err != nil {
			return "", "", err
		}
		for _, c := range runs.CheckRuns {
			switch {
			case c.Status != "completed":
				pending = true
			case c.Conclusion == "success":
				passed = true
			case c.Conclusion == "cancelled":
				canceled = true
			case c.Conclusion != "neutral" && c.Conclusion != "skipped":
				log += fmt.Sprintf("%s: %s %s %s\n", c.Name, c.Conclusion, c.Output.Title, tail(g.clean(c.Output.Summary), 4<<10))
			}
		}
		if len(runs.CheckRuns) < 100 {
			break
		}
	}
	var s struct {
		State    string `json:"state"`
		Total    int    `json:"total_count"`
		Statuses []struct {
			State, Context, Description string
		} `json:"statuses"`
	}
	if err := g.do(ctx, "GET", commit+"/status?per_page=100", nil, &s); err != nil {
		return "", "", err
	}
	if s.Total > 0 {
		pending = pending || s.State == "pending"
		passed = passed || s.State == "success"
		if s.State == "failure" || s.State == "error" {
			log += "commit status: " + s.State + "\n"
		}
		for _, x := range s.Statuses {
			if x.State == "failure" || x.State == "error" {
				log += x.Context + ": " + x.Description + "\n"
			}
		}
	}
	return verdict(log, pending, canceled, passed), tail(g.clean(log), 16<<10), nil
}

func (g github) approvals(ctx context.Context, repo string, r request) ([]string, error) {
	reviews, err := pages[struct {
		State    string
		CommitID string `json:"commit_id"`
		User     *struct{ Login string }
	}](ctx, g.client, "/repos/"+repo+"/pulls/"+r.ID+"/reviews")
	if err != nil {
		return nil, err
	}
	last := map[string]bool{}
	for _, v := range reviews { // oldest first
		if v.User != nil && (v.State == "APPROVED" || v.State == "CHANGES_REQUESTED" || v.State == "DISMISSED") {
			last[v.User.Login] = v.State == "APPROVED" && v.CommitID == r.Head
		}
	}
	for _, name := range yes(last) {
		var p struct{ Permission string }
		err := g.do(ctx, "GET", "/repos/"+repo+"/collaborators/"+url.PathEscape(name)+"/permission", nil, &p)
		if err != nil && !errors.Is(err, ports.ErrNotFound) {
			return nil, err
		}
		last[name] = p.Permission == "write" || p.Permission == "admin"
	}
	return yes(last), nil
}

func (g github) merge(ctx context.Context, repo, id, head string) error {
	var r githubRepo
	if err := g.do(ctx, "GET", "/repos/"+repo, nil, &r); err != nil {
		return err
	}
	method := "merge"
	switch {
	case r.Merge:
	case r.Squash:
		method = "squash"
	case r.Rebase:
		method = "rebase"
	}
	var out struct{ Merged bool }
	if err := g.do(ctx, "PUT", "/repos/"+repo+"/pulls/"+id+"/merge", map[string]string{"sha": head, "merge_method": method}, &out); err != nil {
		return err
	}
	if !out.Merged {
		return errors.New("GitHub did not merge the request")
	}
	return nil
}
