package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/forge"
	"github.com/itumor/proofmill/factory/ports"
)

// revertLive opens the revert of a merged request. draft asks the forge whether a request is an open
// draft.
func revertLive(ctx context.Context, f ports.Forge, repo, id string, draft func(ctx context.Context, id string) (bool, error)) (string, error) {
	if !number.MatchString(id) {
		return "", fmt.Errorf("%q is not the number of a request", id)
	}
	done, err := revert(ctx, f, job{key: "live-" + id, requests: []request{{repo: repo, id: id, url: "https://github.com/" + repo + "/pull/" + id}}}, "a test with the real service")
	if err != nil {
		return "", err
	}
	if len(done) != 1 {
		return "", fmt.Errorf("one request has %d reverts", len(done))
	}
	switch r := done[0]; {
	case r.Skipped != "":
		return "", errors.New("no revert was opened: " + r.Skipped)
	case r.Existed:
		return "", errors.New("the revert " + r.URL + " is there from an earlier run, so take another merged request")
	case r.URL == "" || len(r.Commits) == 0:
		return "", fmt.Errorf("the revert has no address or no commits: %+v", r)
	}
	ok, err := draft(ctx, path.Base(done[0].URL))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("the revert " + done[0].URL + " is no open draft")
	}
	return done[0].URL, nil
}

// This test pushes a branch and opens a request, so it needs a variable that nothing else reads.
func TestLiveRevert(t *testing.T) {
	const token, repo, id = "PROOFMILL_GITHUB_TOKEN", "PROOFMILL_GITHUB_REPO", "PROOFMILL_GITHUB_REVERT_REQUEST"
	var missing []string
	for _, v := range []string{token, repo, id} {
		if os.Getenv(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		t.Skip("UNPROVEN: set", strings.Join(missing, ", "))
	}
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"f": {Type: "github", Token: "env:" + token}}}}
	e.Route.To.Connection = "f"
	f, err := forge.New(e)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	link, err := revertLive(ctx, f, os.Getenv(repo), os.Getenv(id), func(ctx context.Context, id string) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/repos/"+os.Getenv(repo)+"/pulls/"+id, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Authorization", "Bearer "+os.Getenv(token))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false, fmt.Errorf("GitHub answers %s for request %s", resp.Status, id)
		}
		var p struct {
			State string
			Draft bool
		}
		err = json.NewDecoder(resp.Body).Decode(&p)
		return p.State == "open" && p.Draft, err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("look at the revert and close it:", link)
}

// The same test with a git repo on this machine and a forge that only remembers what it was asked.
func TestLiveRevertOnStubs(t *testing.T) {
	for title, c := range map[string]struct {
		merged, found, draft bool
		wrong                string
	}{
		"merged":              {true, false, true, ""},
		"not merged":          {false, false, true, "no revert was opened"},
		"reverted before":     {true, true, true, "earlier run"},
		"the forge undrafted": {true, false, false, "no open draft"},
	} {
		t.Run(title, func(t *testing.T) {
			x := newTree(t, lines(nil))
			x.git("checkout", "-qb", "change")
			head := x.commit("Change a line", lines(map[int]string{6: "changed"}))
			x.git("push", "-q", "origin", "HEAD:refs/pull/1/head")
			x.git("checkout", "-q", "main")
			land := ports.Landing{State: "open", Head: head}
			if c.merged {
				x.git("merge", "-q", "--no-ff", "-m", "merge", "change")
				land.State, land.Commit = "merged", x.git("rev-parse", "HEAD")
			}
			x.git("push", "-q", "origin", "main")
			f := &telling{fakeForge: &fakeForge{remotes: map[string]string{"a/b": x.bare}}, landings: map[string]ports.Landing{"a/b 1": land, "a/b 2": {State: "open"}}}
			if c.found {
				f.found = map[string]ports.Request{"revert-live-1-": {ID: "2", URL: "https://forge.example/a/b/2"}}
			}
			_, err := revertLive(t.Context(), f, "a/b", "1", func(_ context.Context, id string) (bool, error) {
				return c.draft && id == "9" && f.opened[0].Draft, nil
			})
			if c.wrong == "" && err != nil || c.wrong != "" && (err == nil || !strings.Contains(err.Error(), c.wrong)) {
				t.Errorf("want %q: %v", c.wrong, err)
			}
			if opened := c.merged && !c.found; (len(f.opened) == 1) != opened {
				t.Fatalf("%d requests", len(f.opened))
			} else if opened {
				if got, err := patchShow(t, x.bare, f.opened[0].Branch); err != nil || got != lines(nil)["x"] {
					t.Errorf("the branch holds %q: %v", got, err)
				}
			}
		})
	}
}
