// Package stub holds local servers with the API shapes that GitHub, Jira and Linear document.
// They are not the real products: a test against them proves our side of the contract only.
package stub

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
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
	Rules   string                      // the mergeable_state of a request without a conflict, "clean" when empty
	Squash  bool                        // the repos allow squash merges only
	Calls   []string

	LabelsRefused bool // the token may read issues and not change them

	Runs map[string]string // the conclusion of the one run of Actions, by commit
	Logs map[string]string // the log of a job of Actions, by its number

	Statuses    map[string][]map[string]any // by commit
	Comments    map[string][]map[string]any // by repo/number
	Refused     map[string]int              // answer this status to a call, keyed as in Calls
	FineGrained bool                        // the token is fine-grained, which cannot read check runs
	Limited     int                         // this many calls run into the secondary rate limit
	NoDrafts    bool                        // the plan of the repos has no draft requests
}

type Pull struct {
	Number                   int
	Title, Body, Base        string
	Author                   string // "factory" when empty
	HeadOwner, HeadRef, repo string
	State                    string
	Merged                   bool
	Method                   string
	MergedAt, MergeSHA       string // the time and the commit of the merge
	Draft                    bool
	Labels                   []string
	computed                 string // the commits for which mergeable was asked before
}

type Issue struct {
	Number              int
	Title, Body, Author string
	Labels              []string
	State               string
	IsPull              bool
	Editors             []string // people who changed the text, "" for a deleted account
	Renamers            []string // people who changed the title
	Deleted             bool
	Milestone           string
	StateReason         string
	Reopened            []string // when it was opened again
}

func NewGitHub(t testing.TB) *GitHub {
	g := &GitHub{t: t, Token: "stub-" + "token", root: t.TempDir(), Pulls: map[string][]*Pull{}, Issues: map[string][]Issue{},
		Reviews: map[string][]map[string]any{}, Writers: map[string]bool{}, Checks: map[string][]map[string]any{},
		Statuses: map[string][]map[string]any{}, Comments: map[string][]map[string]any{}}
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

// Commit adds files on top of a branch and returns the new head. A new branch starts from main,
// because GitHub opens no request between branches without a common history.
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
	for _, from := range []string{branch, "main"} {
		if _, err := run(work, "fetch", "--quiet", "o", from); err != nil {
			continue
		}
		if out, err := run(work, "reset", "--quiet", "--hard", "FETCH_HEAD"); err != nil {
			g.t.Fatal(err, out)
		}
		break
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

// text is null on GitHub when there is none.
func text(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (g *GitHub) json(p *Pull, one bool) map[string]any {
	out := map[string]any{"number": p.Number, "state": p.State, "title": p.Title, "body": text(p.Body), "draft": p.Draft, "user": map[string]any{"login": cmp.Or(p.Author, "factory")}, "html_url": fmt.Sprintf("%s/%s/pull/%d", g.URL, p.repo, p.Number),
		"head": map[string]any{"ref": p.HeadRef, "sha": g.head(p), "label": p.HeadOwner + ":" + p.HeadRef,
			"repo": map[string]any{"full_name": p.HeadOwner + "/" + path.Base(p.repo)}}, "base": map[string]any{"ref": p.Base}, "merged_at": nil}
	if p.Merged {
		out["merged_at"] = cmp.Or(p.MergedAt, "2026-01-01T00:00:00Z")
		out["merge_commit_sha"] = text(p.MergeSHA)
	}
	if one { // the list has neither field
		out["merged"], out["mergeable"], out["merged_by"], out["mergeable_state"] = p.Merged, nil, nil, "unknown"
		if p.Merged {
			out["merged_by"] = map[string]any{"login": "ann"}
		}
	}
	return out
}

// mergedTree is the tree of a merge, and false when the two commits conflict.
func (g *GitHub) mergedTree(repo, base, head string) (string, bool) {
	tree, err := g.git(repo, "merge-tree", "--write-tree", base, head)
	return tree, err == nil
}

func invalid(reply func(int, any), resource, reason string) {
	reply(422, map[string]any{"message": "Validation Failed", "errors": []any{map[string]string{"resource": resource, "code": "custom", "message": reason}}})
}

func (g *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, v any) {
		b, _ := json.Marshal(v)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && code == 200 {
			tag := fmt.Sprintf(`"%x"`, sha256.Sum256(b))
			w.Header().Set("ETag", tag)
			if r.Header.Get("If-None-Match") == tag {
				w.WriteHeader(304)
				return
			}
		}
		w.WriteHeader(code)
		w.Write(append(b, '\n'))
	}
	fail := func(code int, text string) { reply(code, map[string]string{"message": text}) }

	path, isAPI := strings.CutPrefix(r.URL.Path, "/api/v3")
	if r.URL.Path == "/api/graphql" {
		path, isAPI = "/graphql", true
	}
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
	call := r.Method + " " + path
	g.Calls = append(g.Calls, call)
	if v := r.Header.Get("X-GitHub-Api-Version"); v != "" && v != "2022-11-28" {
		fail(400, v+" is not a supported version")
		return
	}
	if g.Limited > 0 {
		g.Limited--
		w.Header().Set("Retry-After", "1")
		fail(403, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.")
		return
	}
	if code := g.Refused[call]; code != 0 {
		fail(code, http.StatusText(code))
		return
	}
	if call == "POST /graphql" {
		g.edits(r, reply)
		return
	}
	q := r.URL.Query()
	size, _ := strconv.Atoi(q.Get("per_page"))
	if size < 1 {
		size = 30
	}
	size = min(size, 100)
	// wrap puts a page into the object that some lists come in.
	page := func(all []any, wrap func([]any) any) {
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
		if part := append([]any{}, all[from:to]...); wrap != nil {
			reply(200, wrap(part))
		} else {
			reply(200, part)
		}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && parts[0] == "user" {
		reply(200, map[string]any{"login": "factory", "id": 1})
		return
	}
	if call == "GET /search/issues" {
		g.search(q, page, reply)
		return
	}
	if len(parts) < 3 || parts[0] != "repos" {
		fail(404, "Not Found")
		return
	}
	repo, rest := parts[1]+"/"+parts[2], parts[3:]
	if _, err := os.Stat(filepath.Join(g.root, repo+".git")); err != nil {
		fail(404, "Not Found")
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	str := func(k string) string { s, _ := in[k].(string); return s }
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
		page(all, nil)
	case route == "POST pulls":
		owner, _, _ := strings.Cut(repo, "/")
		draft, _ := in["draft"].(bool)
		number := 1 // issues and requests share their numbers
		for _, i := range g.Issues[repo] {
			number = max(number, i.Number+1)
		}
		for _, p := range g.Pulls[repo] {
			number = max(number, p.Number+1)
		}
		p := &Pull{Number: number, Title: str("title"), Body: str("body"), Base: str("base"), HeadOwner: owner,
			HeadRef: strings.TrimPrefix(str("head"), owner+":"), repo: repo, State: "open", Draft: draft}
		refuse := func(reason string) { invalid(reply, "PullRequest", reason) }
		for _, b := range []struct{ field, name string }{{"head", p.HeadRef}, {"base", p.Base}} {
			if _, err := g.git(repo, "rev-parse", "--verify", "refs/heads/"+b.name); err != nil {
				refuse(b.field + " is not a branch")
				return
			}
		}
		base, head := "refs/heads/"+p.Base, "refs/heads/"+p.HeadRef
		switch {
		case p.Title == "" || len([]rune(p.Title)) > 256:
			refuse("title is missing or too long")
			return
		case len(p.Body) > 65536:
			refuse("body is too long")
			return
		case draft && g.NoDrafts:
			refuse("Draft pull requests are not supported in this repository.")
			return
		}
		if _, err := g.git(repo, "merge-base", base, head); err != nil {
			refuse("The " + p.HeadRef + " branch has no history in common with " + p.Base)
			return
		}
		if n, _ := g.git(repo, "rev-list", "--count", base+".."+head); n == "0" {
			refuse("No commits between " + p.Base + " and " + p.HeadRef)
			return
		}
		for _, old := range g.Pulls[repo] {
			if old.HeadRef == p.HeadRef && old.HeadOwner == owner && old.Base == p.Base && old.State == "open" {
				refuse("A pull request already exists for " + owner + ":" + p.HeadRef + ".")
				return
			}
		}
		g.Pulls[repo] = append(g.Pulls[repo], p)
		reply(201, g.json(p, true))
	case pull != nil && len(rest) == 2 && r.Method == "GET":
		out := g.json(pull, true)
		// GitHub calculates mergeable after the first question, and again after a push.
		if pull.State == "open" {
			base, head := g.Git(repo, "rev-parse", "refs/heads/"+pull.Base), g.head(pull)
			if pull.computed == base+head {
				_, fits := g.mergedTree(repo, base, head)
				out["mergeable"], out["mergeable_state"] = fits, cmp.Or(g.Rules, "clean")
				if !fits {
					out["mergeable_state"] = "dirty"
				}
			}
			pull.computed = base + head
		}
		reply(200, out)
	case pull != nil && r.Method == "GET" && len(rest) == 3 && rest[2] == "reviews":
		var all []any
		for _, v := range g.Reviews[repo+"/"+rest[1]] {
			all = append(all, v)
		}
		page(all, nil)
	case pull != nil && r.Method == "PUT" && len(rest) == 3 && rest[2] == "merge":
		method := cmp.Or(str("merge_method"), "merge")
		switch sha := str("sha"); {
		case method != "merge" && method != "squash" && method != "rebase":
			invalid(reply, "PullRequest", "merge_method must be one of merge, squash, rebase")
		case pull.State != "open" || pull.Draft || g.Squash && method != "squash":
			fail(405, "Pull Request is not mergeable")
		case sha != "" && sha != g.head(pull): // without sha GitHub merges whatever is there
			fail(409, "Head branch was modified. Review and try the merge again.")
		default:
			base, head := g.Git(repo, "rev-parse", "refs/heads/"+pull.Base), g.head(pull)
			tree, ok := g.mergedTree(repo, base, head)
			if !ok {
				fail(405, "Pull Request is not mergeable")
				return
			}
			merged := head
			if _, err := g.git(repo, "merge-base", "--is-ancestor", base, head); err != nil { // base has moved on
				args := []string{"commit-tree", tree, "-m", "stub", "-p", base}
				if method == "merge" {
					args = append(args, "-p", head)
				}
				merged = g.Git(repo, args...)
			}
			g.Git(repo, "update-ref", "refs/heads/"+pull.Base, merged)
			pull.State, pull.Merged, pull.Method, pull.MergeSHA = "closed", true, method, merged
			reply(200, map[string]any{"merged": true, "sha": merged, "message": "Pull Request successfully merged"})
		}
	case len(rest) == 3 && rest[0] == "collaborators":
		if g.Writers[rest[1]] {
			reply(200, map[string]any{"permission": "write"})
		} else {
			reply(200, map[string]any{"permission": "read"})
		}
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "check-runs":
		if g.FineGrained {
			fail(403, "Resource not accessible by personal access token")
			return
		}
		var all []any
		for _, c := range g.Checks[rest[1]] {
			all = append(all, c)
		}
		page(all, func(part []any) any { return map[string]any{"total_count": len(all), "check_runs": part} })
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "status":
		var all []any
		failed, pending := false, len(g.Statuses[rest[1]]) == 0 // GitHub says pending when there is none
		for _, s := range g.Statuses[rest[1]] {
			all = append(all, s)
			failed = failed || s["state"] == "failure" || s["state"] == "error"
			pending = pending || s["state"] == "pending"
		}
		state := "success"
		if failed {
			state = "failure"
		} else if pending {
			state = "pending"
		}
		page(all, func(part []any) any { return map[string]any{"state": state, "total_count": len(all), "statuses": part} })
	case route == "GET actions/runs":
		var all []any
		if c, ok := g.Runs[q.Get("head_sha")]; ok {
			all = append(all, map[string]any{"id": 900, "conclusion": c, "head_sha": q.Get("head_sha")})
		}
		page(all, func(part []any) any { return map[string]any{"total_count": len(all), "workflow_runs": part} })
	case route == "POST actions/runs/900/rerun-failed-jobs":
		reply(201, map[string]any{})
	case len(rest) == 4 && rest[0] == "actions" && rest[1] == "jobs" && rest[3] == "logs":
		if text, ok := g.Logs[rest[2]]; ok {
			w.Write([]byte(text))
			return
		}
		fail(404, "Not Found")
	case route == "GET labels":
		var all []any
		var seen []string
		for _, i := range g.Issues[repo] {
			for _, l := range i.Labels {
				if !has(seen, l) {
					seen, all = append(seen, l), append(all, map[string]any{"name": l})
				}
			}
		}
		page(all, nil)
	case route == "POST issues":
		i := Issue{Number: 100 + len(g.Issues[repo]), Title: str("title"), Body: str("body"), Author: "factory", State: "open"}
		if i.Title == "" || len(i.Body) > 65536 {
			invalid(reply, "Issue", "title is missing or body is too long")
			return
		}
		if list, _ := in["labels"].([]any); !g.LabelsRefused { // without the right GitHub drops them in silence
			for _, l := range list {
				i.Labels = append(i.Labels, l.(string))
			}
		}
		g.Issues[repo] = append(g.Issues[repo], i)
		reply(201, g.issue(repo, i))
	case len(rest) > 0 && rest[0] == "issues":
		g.issues(r.Method, in, repo, rest, q, page, reply, fail)
	default:
		fail(404, "Not Found")
	}
}

// edits answers the two GraphQL questions of the factory: who changed an issue, and when it was last
// opened again (https://docs.github.com/en/graphql/reference/objects#reopenedevent).
func (g *GitHub) edits(r *http.Request, reply func(int, any)) {
	var in struct {
		Query     string
		Variables struct {
			Owner, Name  string
			Number, Most int
		}
	}
	json.NewDecoder(r.Body).Decode(&in)
	refuse := func(data any, reason string) {
		reply(200, map[string]any{"data": data, "errors": []any{map[string]string{"message": reason}}})
	}
	v := in.Variables
	if strings.Contains(in.Query, "timelineItems(last: 1, itemTypes: REOPENED_EVENT) { nodes { ... on ReopenedEvent { createdAt } } }") {
		for _, i := range g.Issues[v.Owner+"/"+v.Name] {
			if i.Number == v.Number && !i.Deleted {
				nodes := []any{}
				for _, at := range i.Reopened[max(0, len(i.Reopened)-1):] {
					nodes = append(nodes, map[string]any{"createdAt": at})
				}
				reply(200, map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{"timelineItems": map[string]any{"nodes": nodes}}}}})
				return
			}
		}
		refuse(map[string]any{"repository": map[string]any{"issue": nil}}, "Could not resolve to an Issue with the number of "+strconv.Itoa(v.Number)+".")
		return
	}
	if !strings.Contains(in.Query, "userContentEdits(") || !strings.Contains(in.Query, "timelineItems(") {
		refuse(nil, "this server knows only userContentEdits and timelineItems")
		return
	}
	if v.Most < 1 || v.Most > 100 {
		refuse(nil, "first must be between 1 and 100")
		return
	}
	list := func(people []string, key string) any {
		nodes := []any{}
		for _, p := range people[:min(len(people), v.Most)] {
			var who any
			if p != "" {
				who = map[string]any{"login": p}
			}
			nodes = append(nodes, map[string]any{key: who})
		}
		return map[string]any{"totalCount": len(people), "nodes": nodes}
	}
	for _, i := range g.Issues[v.Owner+"/"+v.Name] {
		if i.Number == v.Number && !i.Deleted && !i.IsPull {
			reply(200, map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{
				"userContentEdits": list(i.Editors, "editor"), "timelineItems": list(i.Renamers, "actor")}}}})
			return
		}
	}
	refuse(map[string]any{"repository": map[string]any{"issue": nil}}, "Could not resolve to an Issue with the number of "+strconv.Itoa(v.Number)+".")
}

// has compares label names as GitHub does, without regard to case.
func has(labels []string, name string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, name) })
}

func (g *GitHub) issue(repo string, i Issue) map[string]any {
	labels := []any{}
	for _, l := range i.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	var user, milestone any
	if i.Author != "" {
		user = map[string]any{"login": i.Author}
	}
	if i.Milestone != "" {
		milestone = map[string]any{"title": i.Milestone}
	}
	out := map[string]any{"id": 1000 + i.Number, "node_id": "I_" + strconv.Itoa(i.Number), "number": i.Number, "title": i.Title, "body": text(i.Body), "state": i.State, "labels": labels,
		"user": user, "milestone": milestone, "state_reason": text(i.StateReason), "html_url": fmt.Sprintf("%s/%s/issues/%d", g.URL, repo, i.Number),
		"assignees": []any{}, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}
	if i.IsPull {
		out["pull_request"] = map[string]any{"url": g.URL}
	}
	return out
}

// all is every issue of a repo. Each request is an issue too.
func (g *GitHub) all(repo string) []Issue {
	out := slices.Clone(g.Issues[repo])
	for _, p := range g.Pulls[repo] {
		out = append(out, asIssue(p))
	}
	return slices.DeleteFunc(out, func(i Issue) bool { return i.Deleted })
}

func asIssue(p *Pull) Issue {
	return Issue{Number: p.Number, Title: p.Title, Body: p.Body, Author: cmp.Or(p.Author, "factory"), Labels: p.Labels, State: p.State, IsPull: true}
}

var term = regexp.MustCompile(`(-?)(?:([A-Za-z-]+):)?(?:"([^"]*)"|([^\s"]+))`)

// search refuses what it does not understand, so that a wrong query does not pass as an empty or
// an unfiltered result.
func (g *GitHub) search(query url.Values, page func([]any, func([]any) any), reply func(int, any)) {
	refuse := func(reason string) { invalid(reply, "Search", reason) }
	q := query.Get("q")
	if strings.Count(q, `"`)%2 != 0 {
		refuse("unbalanced quotes in " + q)
		return
	}
	var repos []string
	var filters []func(Issue) bool
	kind, free := false, 0
	for _, m := range term.FindAllStringSubmatch(q, -1) {
		not, name, value := m[1] == "-", m[2], m[3]+m[4]
		var match func(Issue) bool
		switch name + ":" + value {
		case "is:issue", "type:issue":
			kind, match = true, func(i Issue) bool { return !i.IsPull }
		case "is:pr", "is:pull-request", "type:pr":
			kind, match = true, func(i Issue) bool { return i.IsPull }
		case "is:open", "state:open":
			match = func(i Issue) bool { return i.State == "open" }
		case "is:closed", "state:closed":
			match = func(i Issue) bool { return i.State == "closed" }
		case "no:label":
			match = func(i Issue) bool { return len(i.Labels) == 0 }
		case "no:milestone":
			match = func(i Issue) bool { return i.Milestone == "" }
		case "no:assignee":
			match = func(Issue) bool { return true }
		default:
			switch name {
			case "repo":
				if _, err := os.Stat(filepath.Join(g.root, value+".git")); err != nil || not {
					refuse("the repository cannot be searched: " + value)
					return
				}
				repos = append(repos, value)
				continue
			case "label":
				names := []string{value}
				if m[3] == "" {
					names = strings.Split(value, ",") // any of them
				}
				match = func(i Issue) bool {
					return slices.ContainsFunc(names, func(n string) bool { return has(i.Labels, n) })
				}
			case "milestone":
				match = func(i Issue) bool { return strings.EqualFold(i.Milestone, value) }
			case "author":
				match = func(i Issue) bool { return strings.EqualFold(i.Author, value) }
			case "assignee": // nothing here has one
				match = func(Issue) bool { return false }
			case "":
				if m[3] == "" && (strings.Contains(value, ":") || value == "AND" || value == "OR" || value == "NOT") {
					refuse("unknown qualifier " + value)
					return
				}
				free += len(value)
				word := strings.ToLower(value)
				match = func(i Issue) bool { return strings.Contains(strings.ToLower(i.Title+"\n"+i.Body), word) }
			default:
				refuse("unknown qualifier " + name + ":" + value)
				return
			}
		}
		filters = append(filters, func(i Issue) bool { return match(i) != not })
	}
	switch {
	case len(repos) == 0:
		refuse("this server searches only with repo:")
		return
	case !kind:
		refuse("Query must include 'is:issue' or 'is:pull-request'")
		return
	case free > 256:
		refuse("The search is longer than 256 characters.")
		return
	}
	var all []any
	for _, repo := range repos {
		for _, i := range g.all(repo) {
			if !slices.ContainsFunc(filters, func(f func(Issue) bool) bool { return !f(i) }) {
				all = append(all, g.issue(repo, i))
			}
		}
	}
	size, _ := strconv.Atoi(query.Get("per_page"))
	if size < 1 {
		size = 30
	}
	if n, _ := strconv.Atoi(query.Get("page")); (max(n, 1)-1)*min(size, 100) >= 1000 {
		refuse("Only the first 1000 search results are available")
		return
	}
	total := len(all)
	page(all[:min(total, 1000)], func(part []any) any {
		return map[string]any{"total_count": total, "incomplete_results": false, "items": part}
	})
}

func (g *GitHub) issues(method string, in map[string]any, repo string, rest []string, q url.Values, page func([]any, func([]any) any), reply func(int, any), fail func(int, string)) {
	if len(rest) == 1 {
		if method != "GET" {
			fail(404, "Not Found")
			return
		}
		var all []any
		state := q.Get("state")
		for _, i := range g.all(repo) {
			ok := state == "all" || state == "" && i.State == "open" || state == i.State
			for _, want := range strings.Split(q.Get("labels"), ",") {
				ok = ok && (want == "" || has(i.Labels, want))
			}
			if ok {
				all = append(all, g.issue(repo, i))
			}
		}
		page(all, nil)
		return
	}
	var now *Issue
	for n := range g.Issues[repo] {
		if strconv.Itoa(g.Issues[repo][n].Number) == rest[1] {
			now = &g.Issues[repo][n]
		}
	}
	for _, p := range g.Pulls[repo] {
		if now == nil && strconv.Itoa(p.Number) == rest[1] {
			i := asIssue(p)
			now = &i
			defer func() { p.Title, p.Body, p.State, p.Labels = i.Title, i.Body, i.State, i.Labels }()
		}
	}
	switch {
	case now == nil:
		fail(404, "Not Found")
		return
	case now.Deleted:
		fail(410, "This issue was deleted")
		return
	}
	key := repo + "/" + rest[1]
	switch route := method + " " + strings.Join(rest[2:], "/"); {
	case route == "GET ":
		reply(200, g.issue(repo, *now))
	case route == "PATCH ":
		next := *now
		for field, v := range in {
			s, isText := v.(string)
			switch {
			case field == "title" && s != "":
				next.Title = s
			case field == "body" && (isText || v == nil):
				next.Body = s
			case field == "state" && (s == "open" || s == "closed"):
				next.State = s
			case field == "state_reason" && (v == nil || slices.Contains([]string{"completed", "not_planned", "duplicate", "reopened"}, s)):
				next.StateReason = s
			default:
				invalid(reply, "Issue", "invalid value for "+field)
				return
			}
		}
		if now.State == "closed" && next.State == "open" {
			next.Reopened = append(slices.Clone(next.Reopened), time.Now().UTC().Format(time.RFC3339))
		}
		*now = next
		reply(200, g.issue(repo, next))
	case route == "GET comments":
		var all []any
		for _, c := range g.Comments[key] {
			all = append(all, c)
		}
		page(all, nil)
	case route == "POST comments":
		body, _ := in["body"].(string)
		if body == "" || len(body) > 65536 {
			invalid(reply, "IssueComment", "body is missing or too long")
			return
		}
		c := map[string]any{"id": len(g.Calls), "body": body, "user": map[string]any{"login": "factory", "type": "User"},
			"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}
		g.Comments[key] = append(g.Comments[key], c)
		reply(201, c)
	case route == "GET dependencies/blocked_by":
		page(nil, nil)
	case len(rest) < 3 || rest[2] != "labels":
		fail(404, "Not Found") // such as parent, which an issue without one does not have
	case method != "GET" && g.LabelsRefused:
		fail(403, "Resource not accessible by integration")
	case route == "GET labels":
		page(g.issue(repo, *now)["labels"].([]any), nil)
	case route == "POST labels":
		list, _ := in["labels"].([]any)
		if len(list) == 0 {
			invalid(reply, "Label", "labels is missing")
			return
		}
		for _, l := range list {
			if l, _ := l.(string); !has(now.Labels, l) {
				now.Labels = append(slices.Clone(now.Labels), l)
			}
		}
		reply(200, g.issue(repo, *now)["labels"])
	case method == "DELETE" && len(rest) > 3:
		name := strings.Join(rest[3:], "/")
		if !has(now.Labels, name) {
			fail(404, "Label does not exist")
			return
		}
		now.Labels = slices.DeleteFunc(slices.Clone(now.Labels), func(l string) bool { return strings.EqualFold(l, name) })
		reply(200, g.issue(repo, *now)["labels"])
	default:
		fail(404, "Not Found")
	}
}

// Basic is the header that git sends for a token.
func Basic(user, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}
