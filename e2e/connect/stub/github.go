// Package stub holds local servers with the API shapes that GitHub, Jira and Linear document.
// They are not the real products: a test against them proves our side of the contract only.
package stub

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// GitHub answers like a GitHub Enterprise Server below /api/v3 and serves real git repos.
// Shapes: https://docs.github.com/en/rest/pulls/pulls, /pulls/reviews, /checks/runs,
// /commits/statuses, /repos/repos and /issues/issues.
type GitHub struct {
	*httptest.Server
	Token string

	mu      sync.Mutex
	t       testing.TB
	root    string
	Pulls   map[string][]*Pull // by repo
	Issues  map[string][]Issue
	Reviews map[string][]map[string]any // by repo/number
	Writers map[string]bool             // people with write access
	Checks  map[string][]map[string]any // by commit
	Squash  bool                        // the repos allow squash merges only
	Calls   []string

	LabelsRefused bool // the token may read issues and not change them
}

type Pull struct {
	Number                   int
	Title, Body, Base        string
	HeadOwner, HeadRef, repo string
	State                    string
	Merged                   bool
	Method                   string
}

type Issue struct {
	Number              int
	Title, Body, Author string
	Labels              []string
	State               string
	IsPull              bool
	Editors             []string // people who changed the text
}

func NewGitHub(t testing.TB) *GitHub {
	g := &GitHub{t: t, Token: "stub-" + "token", root: t.TempDir(), Pulls: map[string][]*Pull{}, Issues: map[string][]Issue{},
		Reviews: map[string][]map[string]any{}, Writers: map[string]bool{}, Checks: map[string][]map[string]any{}}
	g.Server = httptest.NewServer(g)
	t.Cleanup(g.Close)
	return g
}

// Git runs git in the bare repo.
func (g *GitHub) Git(repo string, args ...string) string {
	out, err := g.git(repo, args...)
	if err != nil {
		g.t.Errorf("git %v: %v: %s", args, err, out)
	}
	return out
}

func (g *GitHub) git(repo string, args ...string) (string, error) {
	return run(filepath.Join(g.root, repo+".git"), args...)
}

func run(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=stub", "GIT_AUTHOR_EMAIL=stub@example.com", "GIT_COMMITTER_NAME=stub", "GIT_COMMITTER_EMAIL=stub@example.com"}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Commit adds files on top of a branch and returns the new head.
func (g *GitHub) Commit(repo, branch string, files map[string]string) string {
	g.t.Helper()
	bare := filepath.Join(g.root, repo+".git")
	work, err := os.MkdirTemp(g.root, "work")
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := os.Stat(bare); err != nil {
		if out, err := run(g.root, "init", "--quiet", "--bare", "-b", "main", bare); err != nil {
			g.t.Fatal(err, out)
		}
		g.Git(repo, "config", "http.receivepack", "true")
	}
	for _, args := range [][]string{{"init", "--quiet", "-b", branch}, {"remote", "add", "o", bare}} {
		if out, err := run(work, args...); err != nil {
			g.t.Fatal(err, out)
		}
	}
	if _, err := run(work, "fetch", "--quiet", "o", branch); err == nil {
		if out, err := run(work, "reset", "--quiet", "--hard", "FETCH_HEAD"); err != nil {
			g.t.Fatal(err, out)
		}
	}
	for name, text := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(work, name)), 0o755)
		os.WriteFile(filepath.Join(work, name), []byte(text), 0o644)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "--quiet", "--allow-empty", "-m", "stub"}, {"push", "--quiet", "o", "HEAD:refs/heads/" + branch}} {
		if out, err := run(work, args...); err != nil {
			g.t.Fatal(err, out)
		}
	}
	head, _ := run(work, "rev-parse", "HEAD")
	return head
}

func (g *GitHub) Branches(repo string) []string {
	return strings.Fields(g.Git(repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"))
}

func (g *GitHub) head(p *Pull) string {
	h, _ := g.git(p.repo, "rev-parse", "refs/heads/"+p.HeadRef)
	return h
}

func (g *GitHub) json(p *Pull, one bool) map[string]any {
	out := map[string]any{"number": p.Number, "state": p.State, "title": p.Title, "body": p.Body, "html_url": fmt.Sprintf("%s/%s/pull/%d", g.URL, p.repo, p.Number),
		"head": map[string]any{"ref": p.HeadRef, "sha": g.head(p), "label": p.HeadOwner + ":" + p.HeadRef,
			"repo": map[string]any{"full_name": p.HeadOwner + "/" + path.Base(p.repo)}}, "base": map[string]any{"ref": p.Base}, "merged_at": nil}
	if p.Merged {
		out["merged_at"] = "2026-01-01T00:00:00Z"
	}
	if one { // the list has neither field
		out["merged"], out["mergeable"] = p.Merged, true
	}
	return out
}

func (g *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(code int, text string) { reply(code, map[string]string{"message": text}) }

	if r.URL.Path == "/api/graphql" && r.Header.Get("Authorization") == "Bearer "+g.Token {
		g.edits(r, reply)
		return
	}
	path, isAPI := strings.CutPrefix(r.URL.Path, "/api/v3")
	if !isAPI {
		user, pass, _ := r.BasicAuth()
		if user != "x-access-token" || subtle.ConstantTimeCompare([]byte(pass), []byte(g.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(401)
			return
		}
		exe, _ := exec.LookPath("git")
		(&cgi.Handler{Path: exe, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + g.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=factory",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}}).ServeHTTP(w, r)
		return
	}
	if a := r.Header.Get("Authorization"); a != "Bearer "+g.Token && a != "token "+g.Token {
		fail(401, "Bad credentials")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Calls = append(g.Calls, r.Method+" "+path)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && parts[0] == "user" {
		reply(200, map[string]any{"login": "factory", "id": 1})
		return
	}
	if len(parts) < 3 || parts[0] != "repos" {
		fail(404, "Not Found")
		return
	}
	repo, rest, q := parts[1]+"/"+parts[2], parts[3:], r.URL.Query()
	if _, err := os.Stat(filepath.Join(g.root, repo+".git")); err != nil {
		fail(404, "Not Found")
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	size, _ := strconv.Atoi(q.Get("per_page"))
	if size < 1 {
		size = 30
	}
	page := func(all []any) {
		n, _ := strconv.Atoi(q.Get("page"))
		from := min(max(n-1, 0)*size, len(all))
		to := min(from+size, len(all))
		if to < len(all) {
			next := *r.URL
			nq := next.Query()
			nq.Set("page", strconv.Itoa(max(n, 1)+1))
			next.RawQuery = nq.Encode()
			w.Header().Set("Link", fmt.Sprintf(`<%s%s>; rel="next"`, g.URL, next.String()))
		}
		reply(200, append([]any{}, all[from:to]...))
	}
	var pull *Pull
	if len(rest) > 1 && rest[0] == "pulls" {
		for _, p := range g.Pulls[repo] {
			if strconv.Itoa(p.Number) == rest[1] {
				pull = p
			}
		}
		if pull == nil {
			fail(404, "Not Found")
			return
		}
	}

	switch route := r.Method + " " + strings.Join(rest, "/"); {
	case route == "GET ":
		reply(200, map[string]any{"full_name": repo, "default_branch": "main", "permissions": map[string]bool{"push": true, "pull": true},
			"allow_merge_commit": !g.Squash, "allow_squash_merge": true, "allow_rebase_merge": true})
	case route == "GET pulls":
		var all []any
		for i := len(g.Pulls[repo]) - 1; i >= 0; i-- {
			p := g.Pulls[repo][i]
			if h := q.Get("head"); (h == "" || h == p.HeadOwner+":"+p.HeadRef) && (q.Get("base") == "" || q.Get("base") == p.Base) &&
				(q.Get("state") == "all" || p.State == "open") {
				all = append(all, g.json(p, false))
			}
		}
		page(all)
	case route == "POST pulls":
		owner, _, _ := strings.Cut(repo, "/")
		p := &Pull{Number: len(g.Pulls[repo]) + 1, Title: str("title"), Body: str("body"), Base: str("base"), HeadOwner: owner, HeadRef: str("head"), repo: repo, State: "open"}
		if _, err := g.git(repo, "rev-parse", "--verify", "refs/heads/"+p.HeadRef); err != nil || len(p.Body) > 65536 || len([]rune(p.Title)) > 256 {
			fail(422, "Validation Failed")
			return
		}
		for _, old := range g.Pulls[repo] {
			if old.HeadRef == p.HeadRef && old.HeadOwner == owner && old.State == "open" {
				fail(422, "A pull request already exists for "+owner+":"+p.HeadRef)
				return
			}
		}
		g.Pulls[repo] = append(g.Pulls[repo], p)
		reply(201, g.json(p, true))
	case pull != nil && len(rest) == 2 && r.Method == "GET":
		reply(200, g.json(pull, true))
	case pull != nil && r.Method == "GET" && rest[2] == "reviews":
		var all []any
		for _, v := range g.Reviews[repo+"/"+rest[1]] {
			all = append(all, v)
		}
		page(all)
	case pull != nil && r.Method == "PUT" && rest[2] == "merge":
		method := str("merge_method")
		switch sha := str("sha"); {
		case pull.State != "open" || g.Squash && method != "squash":
			fail(405, "Pull Request is not mergeable")
		case sha != "" && sha != g.head(pull): // without sha GitHub merges whatever is there
			fail(409, "Head branch was modified. Review and try the merge again.")
		default:
			g.Git(repo, "update-ref", "refs/heads/"+pull.Base, g.head(pull))
			pull.State, pull.Merged, pull.Method = "closed", true, method
			reply(200, map[string]any{"merged": true, "sha": g.head(pull), "message": "Pull Request successfully merged"})
		}
	case len(rest) == 3 && rest[0] == "collaborators":
		if g.Writers[rest[1]] {
			reply(200, map[string]any{"permission": "write"})
		} else {
			reply(200, map[string]any{"permission": "read"})
		}
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "check-runs":
		runs := g.Checks[rest[1]]
		reply(200, map[string]any{"total_count": len(runs), "check_runs": append([]map[string]any{}, runs...)})
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "status":
		reply(200, map[string]any{"state": "pending", "total_count": 0, "statuses": []any{}}) // GitHub says pending when there is none
	case rest[0] == "issues":
		g.issues(r.Method, in, repo, rest, q.Get("labels"), q.Get("state"), page, reply, fail)
	default:
		fail(404, "Not Found")
	}
}

// edits answers the one GraphQL question of the factory: who changed an issue.
func (g *GitHub) edits(r *http.Request, reply func(int, any)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var in struct {
		Query     string
		Variables struct {
			Owner, Name string
			Number      int
		}
	}
	json.NewDecoder(r.Body).Decode(&in)
	g.Calls = append(g.Calls, "POST /graphql")
	nodes := []any{}
	for _, i := range g.Issues[in.Variables.Owner+"/"+in.Variables.Name] {
		for _, e := range i.Editors {
			if i.Number == in.Variables.Number {
				nodes = append(nodes, map[string]any{"editor": map[string]any{"login": e}})
			}
		}
	}
	list := func(n []any) any { return map[string]any{"totalCount": len(n), "nodes": n} }
	reply(200, map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{"userContentEdits": list(nodes), "timelineItems": list([]any{})}}}})
}

func (g *GitHub) issue(repo string, i Issue) map[string]any {
	labels := []any{}
	for _, l := range i.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	out := map[string]any{"id": 1000 + i.Number, "node_id": "I_" + strconv.Itoa(i.Number), "number": i.Number, "title": i.Title, "body": i.Body, "state": i.State, "labels": labels,
		"user": map[string]any{"login": i.Author}, "html_url": fmt.Sprintf("%s/%s/issues/%d", g.URL, repo, i.Number),
		"assignees": []any{}, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}
	if i.IsPull {
		out["pull_request"] = map[string]any{"url": g.URL}
	}
	return out
}

func (g *GitHub) issues(method string, in map[string]any, repo string, rest []string, labels, state string, page func([]any), reply func(int, any), fail func(int, string)) {
	if len(rest) == 1 {
		var all []any
		for _, i := range g.Issues[repo] {
			ok := state == "all" || state == "" && i.State == "open" || state == i.State
			for _, want := range strings.Split(labels, ",") {
				found := want == ""
				for _, l := range i.Labels {
					found = found || strings.EqualFold(l, want)
				}
				ok = ok && found
			}
			if ok {
				all = append(all, g.issue(repo, i))
			}
		}
		page(all)
		return
	}
	for n, i := range g.Issues[repo] {
		if strconv.Itoa(i.Number) != rest[1] {
			continue
		}
		now := &g.Issues[repo][n]
		switch {
		case len(rest) == 2:
			reply(200, g.issue(repo, *now))
		case rest[2] == "comments" || rest[2] == "dependencies":
			reply(200, []any{})
		case rest[2] != "labels":
			fail(404, "Not Found") // such as parent, which an issue without one does not have
		case method != "GET" && g.LabelsRefused:
			fail(403, "Resource not accessible by integration")
		case method == "POST":
			list, _ := in["labels"].([]any)
			for _, l := range list {
				if l, _ := l.(string); !slices.Contains(now.Labels, l) {
					now.Labels = append(slices.Clone(now.Labels), l)
				}
			}
			reply(200, g.issue(repo, *now)["labels"])
		case method == "DELETE" && len(rest) == 4:
			now.Labels = slices.DeleteFunc(slices.Clone(now.Labels), func(l string) bool { return l == rest[3] })
			reply(200, g.issue(repo, *now)["labels"])
		default:
			reply(200, g.issue(repo, *now)["labels"])
		}
		return
	}
	fail(404, "Not Found")
}

// Basic is the header that git sends for a token.
func Basic(user, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}
