package forge

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sortie-ai/sortie/factory/ports"
)

type gitea struct{ *client }

type giteaPull struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Base   struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

func (p giteaPull) request() request {
	r := request{Request: ports.Request{ID: strconv.Itoa(p.Number), URL: p.URL, Head: p.Head.SHA}, state: p.State, body: p.Body, settled: true}
	if p.Merged {
		r.state = "merged"
	}
	return r
}

func (g gitea) path() string { return "/pulls/" }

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

func (g gitea) find(ctx context.Context, repo, base, branch string) ([]request, error) {
	all, err := pages[giteaPull](ctx, g.client, "/repos/"+repo+"/pulls?state=all&sort=recentupdate")
	var out []request
	for _, p := range all {
		// The head repo is empty after its deletion, and then it was a fork.
		if p.Head.Ref == branch && p.Base.Ref == base && p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, repo) {
			out = append(out, p.request())
		}
	}
	return out, err
}

func (g gitea) open(ctx context.Context, in ports.OpenIn) (request, error) {
	var p giteaPull
	err := g.do(ctx, "POST", "/repos/"+in.Repo+"/pulls",
		map[string]string{"base": in.Base, "head": in.Branch, "title": in.Title, "body": in.Body}, &p)
	return p.request(), err
}

func (g gitea) get(ctx context.Context, repo, id string) (request, error) {
	var p giteaPull
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+id, nil, &p)
	return p.request(), err
}

func (g gitea) ci(ctx context.Context, repo string, r request) (string, string, error) {
	var s struct {
		State    string `json:"state"`
		Statuses []struct {
			Status, Context, Description string
		} `json:"statuses"`
	}
	if err := g.do(ctx, "GET", "/repos/"+repo+"/commits/"+r.Head+"/status", nil, &s); err != nil {
		return "", "", err
	}
	if len(s.Statuses) == 0 {
		return "none", "", nil
	}
	log := ""
	for _, x := range s.Statuses {
		if x.Status == "failure" || x.Status == "error" {
			log += x.Context + ": " + x.Description + "\n"
		}
	}
	switch s.State {
	case "success":
		return "passed", "", nil
	case "pending", "running":
		return "pending", "", nil
	}
	return "failed", tail(log, 16<<10), nil
}

func (g gitea) approvals(ctx context.Context, repo string, r request) ([]string, error) {
	reviews, err := pages[struct {
		State     string
		Stale     bool
		Official  bool
		Dismissed bool
		CommitID  string `json:"commit_id"`
		User      *struct{ Login string }
	}](ctx, g.client, "/repos/"+repo+"/pulls/"+r.ID+"/reviews")
	if err != nil {
		return nil, err
	}
	last := map[string]bool{}
	for _, v := range reviews { // oldest first
		if v.User != nil && (v.State == "APPROVED" || v.State == "REQUEST_CHANGES") {
			last[v.User.Login] = v.State == "APPROVED" && v.Official && !v.Stale && !v.Dismissed && v.CommitID == r.Head
		}
	}
	return yes(last), nil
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
