package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/connect/stub"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// Real forges. This test merges a request, so it needs a variable that nothing else reads.
var liveForges = map[string]struct{ kind, token, repo, request, approver string }{
	"GitHub.com": {"github", "PROOFMILL_GITHUB_TOKEN", "PROOFMILL_GITHUB_REPO", "PROOFMILL_GITHUB_MERGE_REQUEST", "PROOFMILL_GITHUB_APPROVER_TOKEN"},
	"GitLab.com": {"gitlab", "PROOFMILL_GITLAB_TOKEN", "PROOFMILL_GITLAB_REPO", "PROOFMILL_GITLAB_MERGE_REQUEST", "PROOFMILL_GITLAB_APPROVER_TOKEN"},
}

// liveForge connects to a row of the table. Without a url it is the public service.
func liveForge(name, url string) (*Forge, error) {
	s := liveForges[name]
	c := config.Connection{Type: s.kind, URL: url, Token: "env:" + s.token}
	if os.Getenv(s.approver) != "" {
		c.Approver = "env:" + s.approver
	}
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"f": c}}}
	e.Route.To.Connection = "f"
	f, err := New(e)
	if err != nil {
		return nil, err
	}
	return f.(*Forge), nil
}

// mergeLive merges an open request with the calls that a merge without a person makes.
func mergeLive(ctx context.Context, f *Forge, repo, id string) error {
	st, err := f.State(ctx, repo, id)
	if err != nil {
		return err
	}
	if st.State != "open" || st.CI != "passed" {
		return fmt.Errorf("the request must be open with passed CI: it is %s, and its CI is %s", st.State, st.CI)
	}
	if len(st.Approvals) > 0 {
		return fmt.Errorf("%s approved the request, so this would prove nothing about a merge without a person", strings.Join(st.Approvals, ", "))
	}
	if _, err := f.Approve(ctx, repo, id, st.Head); err != nil { // nothing happens without a second account
		return fmt.Errorf("the second account: %w", err)
	}
	// Only a request that could merge now shows that the wrong head is the reason of the refusal.
	for i := 0; ; i++ {
		r, err := f.get(ctx, repo, id)
		if err != nil {
			return err
		}
		if r.settled && r.barred == "" {
			break
		}
		if i == 60 {
			return fmt.Errorf("the forge does not allow the merge: %s", r.barred)
		}
		if err := f.pause(ctx); err != nil {
			return err
		}
	}
	other := strings.Repeat("0", len(st.Head))
	if err := f.Merge(ctx, repo, id, other); err == nil || !strings.Contains(err.Error(), "the judged one was") {
		return fmt.Errorf("the factory did not refuse a wrong head: %v", err)
	}
	var h *httpError
	if err := f.merge(ctx, repo, id, other); !errors.As(err, &h) || h.code != http.StatusConflict { // and the forge itself
		return fmt.Errorf("the forge did not refuse a wrong head with 409: %v", err)
	}
	if err := f.Merge(ctx, repo, id, st.Head); err != nil {
		return err
	}
	now, err := f.Landed(ctx, repo, id)
	if err != nil {
		return err
	}
	if now.State != "merged" || now.Head != st.Head || !fullSHA.MatchString(now.Commit) {
		return fmt.Errorf("after the merge the forge says %+v", now)
	}
	return nil
}

func TestLiveMerge(t *testing.T) {
	for name, s := range liveForges {
		t.Run(name, func(t *testing.T) {
			var missing []string
			for _, v := range []string{s.token, s.repo, s.request} {
				if os.Getenv(v) == "" {
					missing = append(missing, v)
				}
			}
			if len(missing) > 0 {
				t.Skip("UNPROVEN: set", strings.Join(missing, ", "))
			}
			f, err := liveForge(name, "")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			if err := mergeLive(ctx, f, os.Getenv(s.repo), os.Getenv(s.request)); err != nil {
				t.Error(err)
			}
		})
	}
}

// The same test on stubs, so that it works on the day when somebody sets a variable.
func TestLiveMergeOnStubs(t *testing.T) {
	check := func(t *testing.T, err error, wrong string) {
		t.Helper()
		if wrong == "" && err != nil || wrong != "" && (err == nil || !strings.Contains(err.Error(), wrong)) {
			t.Errorf("want %q: %v", wrong, err)
		}
	}
	for ci, wrong := range map[string]string{"success": "", "failure": "its CI is failed"} {
		t.Run("GitHub.com/"+ci, func(t *testing.T) {
			g := stub.NewGitHub(t)
			g.Commit("o/a", "main", map[string]string{"a": "1"})
			head := g.Commit("o/a", "b", map[string]string{"a": "2"})
			g.Checks[head] = []map[string]any{{"name": "ci", "status": "completed", "conclusion": ci}}
			t.Setenv("PROOFMILL_GITHUB_TOKEN", g.Token)
			t.Setenv("PROOFMILL_GITHUB_APPROVER_TOKEN", "")
			f, err := liveForge("GitHub.com", g.URL)
			if err != nil {
				t.Fatal(err)
			}
			f.wait = time.Millisecond
			r, err := f.Open(t.Context(), ports.OpenIn{Repo: "o/a", Base: "main", Branch: "b", Title: "T"})
			if err != nil {
				t.Fatal(err)
			}
			check(t, mergeLive(t.Context(), f, "o/a", r.ID), wrong)
			if g.Pulls["o/a"][0].Merged != (wrong == "") {
				t.Error("merged:", g.Pulls["o/a"][0].Merged)
			}
		})
	}
	for title, c := range map[string]struct {
		careless bool // the forge merges whatever head it is asked for
		level    int  // role of the second account
		wrong    string
	}{
		"with a second account":        {false, 30, ""},
		"the forge ignores the head":   {true, 30, "did not refuse a wrong head"},
		"the second one may not write": {false, 20, "may not write"},
	} {
		t.Run("GitLab.com/"+title, func(t *testing.T) {
			state, approved := "opened", 0
			mr := "/projects/o%2Fa/merge_requests/1"
			a := m{
				"GET " + mr: func(m) (int, any) {
					return 200, gitlabMR(m{"state": state, "author": login("factory"), "merge_commit_sha": shaB, "head_pipeline": m{"id": 3, "sha": shaA, "status": "success"}})
				},
				"GET " + mr + "/reviewers": []m{}, "GET " + mr + "/approvals": m{}, "GET /user": login("second"),
				"GET /projects/o%2Fa/members/all": []m{{"username": "second", "state": "active", "access_level": c.level}},
				"POST " + mr + "/approve": func(in m) (int, any) {
					if in["sha"] == shaA {
						approved++
					}
					return 201, m{}
				},
				"PUT " + mr + "/merge": func(in m) (int, any) {
					if in["sha"] != shaA && !c.careless {
						return 409, m{"message": "SHA does not match HEAD of source branch"}
					}
					state = "merged"
					return 200, gitlabMR(m{"state": state})
				},
			}
			t.Setenv("PROOFMILL_GITLAB_TOKEN", token)
			t.Setenv("PROOFMILL_GITLAB_APPROVER_TOKEN", "second-"+"credential")
			f, err := liveForge("GitLab.com", answers(t, "gitlab", a).web)
			if err != nil {
				t.Fatal(err)
			}
			f.wait = time.Millisecond
			check(t, mergeLive(t.Context(), f, "o/a", "1"), c.wrong)
			if (approved == 1) != (c.level >= 30) {
				t.Errorf("%d approvals", approved)
			}
			if c.level < 30 && state != "opened" {
				t.Error("merged without the second account")
			}
		})
	}
}
