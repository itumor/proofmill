package forge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

type m = map[string]any

var (
	shaA  = strings.Repeat("a", 40)
	shaB  = strings.Repeat("b", 40)
	token = "tok-" + "0123456789abcdefghij"
)

// answers serves fixed answers by "METHOD /path". A func gets the request body, a []byte goes out
// as it is, and a list has one page. Shapes: https://docs.gitlab.com/api/merge_requests/ and the
// API page of a Gitea server.
func answers(t *testing.T, typ string, a m) *Forge {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()[len("/api/v4"):] // all three have this length
		v, ok := a[r.Method+" "+p]
		if f, isFunc := v.(func(m) (int, any)); isFunc {
			var in m
			json.NewDecoder(r.Body).Decode(&in)
			var code int
			code, v = f(in)
			w.WriteHeader(code)
		}
		if f, isFunc := v.(func(page string) any); isFunc {
			v = f(r.URL.Query().Get("page"))
		} else if _, list := v.([]m); list && r.URL.Query().Get("page") > "1" {
			v = []m{}
		}
		switch b, raw := v.([]byte); {
		case !ok:
			http.NotFound(w, r)
		case raw:
			w.Write(b)
		default:
			json.NewEncoder(w).Encode(v)
		}
	}))
	t.Cleanup(s.Close)
	return connect(t, typ, s.URL, token)
}

const mrPath = "/projects/g%2Fsub%2Fp/merge_requests/1"

func gitlabMR(extra m) m {
	out := m{"iid": 1, "state": "opened", "sha": shaA, "detailed_merge_status": "mergeable", "source_project_id": 1, "target_project_id": 1}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// GitLab learns about a push in a background job, so for a moment it knows nothing about the branch.
func TestGitLabLearnsTheBranchLate(t *testing.T) {
	for field, want := range map[string]int{"source_branch": 3, "target_branch": 1} { // the second is the control
		calls := 0
		f := answers(t, "gitlab", m{"POST /projects/a%2Fb/merge_requests": func(m) (int, any) {
			if calls++; calls < 3 {
				return 400, m{"message": m{field: []string{"does not exist"}}}
			}
			return 201, gitlabMR(nil)
		}})
		_, err := f.Open(t.Context(), ports.OpenIn{Repo: "a/b", Base: "main", Branch: "x", Title: "T"})
		if calls != want || (err == nil) != (want == 3) {
			t.Error(field, calls, err)
		}
	}
}

func TestGitLabCI(t *testing.T) {
	pipe := func(sha, status string) m { return m{"head_pipeline": m{"id": 3, "sha": sha, "status": status}} }
	for name, c := range map[string]struct {
		mr      m
		parents []string
		want    string
	}{
		"no CI":                   {m{}, nil, "none"},
		"still preparing":         {m{"detailed_merge_status": "preparing"}, nil, "pending"},
		"still checking":          {m{"detailed_merge_status": "checking"}, nil, "pending"},
		"required and running":    {m{"detailed_merge_status": "ci_still_running"}, nil, "pending"},
		"required and missing":    {m{"detailed_merge_status": "ci_must_pass"}, nil, "pending"},
		"passed":                  {pipe(shaA, "success"), nil, "passed"},
		"failed":                  {pipe(shaA, "failed"), nil, "failed"},
		"canceled proves nothing": {pipe(shaA, "canceled"), nil, "failed"},
		"skipped proves nothing":  {pipe(shaA, "skipped"), nil, "failed"},
		"manual":                  {pipe(shaA, "manual"), nil, "pending"},
		"older push":              {pipe(shaB, "success"), []string{shaA}, "pending"},
		"unknown commit":          {pipe(shaB, "success"), nil, "pending"},
		"merged result":           {pipe(shaB, "success"), []string{strings.Repeat("c", 40), shaA}, "passed"},
		"result of an older push": {pipe(shaB, "success"), []string{strings.Repeat("c", 40), shaB}, "pending"},
	} {
		a := m{"GET " + mrPath: gitlabMR(c.mr), "GET " + mrPath + "/approvals": m{}, "GET /projects/g%2Fsub%2Fp/pipelines/3/jobs": []m{}}
		if c.parents != nil {
			a["GET /projects/g%2Fsub%2Fp/repository/commits/"+shaB] = m{"parent_ids": c.parents}
		}
		if s, err := answers(t, "gitlab", a).State(t.Context(), "g/sub/p", "1"); err != nil || s.CI != c.want {
			t.Errorf("%s: got %q, want %q: %v", name, s.CI, c.want, err)
		}
	}
}

// The end of a long log arrives, and nothing of the credential, not even the half that a cut leaves.
func TestGitLabJobLog(t *testing.T) {
	a := m{"GET " + mrPath: gitlabMR(m{"head_pipeline": m{"id": 3, "sha": shaA, "status": "failed"}}), "GET " + mrPath + "/approvals": m{},
		"GET /projects/g%2Fsub%2Fp/pipelines/3/jobs": []m{{"id": 7, "name": "test"}}}
	f := answers(t, "gitlab", a)
	_, _, secrets := f.Remote("g/sub/p")
	for _, secret := range secrets {
		end := strings.Repeat("y", 4<<10-20) + " THE ERROR"
		a["GET /projects/g%2Fsub%2Fp/jobs/7/trace"] = []byte(strings.Repeat("noise line\n", 900_000) + secret + end)
		s, err := f.State(t.Context(), "g/sub/p", "1")
		if err != nil || !strings.HasSuffix(strings.TrimSpace(s.CILog), "THE ERROR") {
			t.Fatal("the end of the log is missing", err)
		}
		if strings.Contains(s.CILog, secret[len(secret)-8:]) {
			t.Error("a part of the credential is in the log")
		}
	}
	a["GET "+mrPath] = func(m) (int, any) { return 403, m{"message": "bad " + token + strings.Repeat("z", 295)} }
	if _, err := f.State(t.Context(), "g/sub/p", "1"); err == nil || strings.Contains(err.Error(), token[len(token)-5:]) {
		t.Error("a part of the credential is in the error:", err)
	}
}

func TestGitLabApprovals(t *testing.T) {
	version := func(sha, at string) m { return m{"head_commit_sha": sha, "created_at": "2026-01-01T" + at + "Z"} }
	for name, c := range map[string]struct {
		level    int
		state    string
		versions []m // newest first
		want     int
	}{
		"right head":                  {30, "active", []m{version(shaA, "10:00:00")}, 1},
		"a blocked person":            {30, "blocked", []m{version(shaA, "10:00:00")}, 0},
		"a Reporter":                  {20, "active", []m{version(shaA, "10:00:00")}, 0},
		"before the push":             {30, "active", []m{version(shaA, "13:00:00"), version(shaB, "10:00:00")}, 0},
		"the target branch moved":     {30, "active", []m{version(shaA, "13:00:00"), version(shaA, "10:00:00")}, 1},
		"back to an older head":       {30, "active", []m{version(shaA, "13:00:00"), version(shaB, "12:30:00"), version(shaA, "10:00:00")}, 0},
		"a push GitLab still handles": {30, "active", []m{version(shaB, "10:00:00")}, 0},
		"no version yet":              {30, "active", []m{}, 0},
	} {
		f := answers(t, "gitlab", m{"GET " + mrPath: gitlabMR(nil), "GET " + mrPath + "/versions": c.versions,
			"GET " + mrPath + "/approvals":            m{"approved_by": []m{{"user": m{"id": 5, "username": "ann"}, "approved_at": "2026-01-01T12:00:00Z"}}},
			"GET /projects/g%2Fsub%2Fp/members/all/5": m{"access_level": c.level, "state": c.state}})
		if s, err := f.State(t.Context(), "g/sub/p", "1"); err != nil || len(s.Approvals) != c.want {
			t.Errorf("%s: %v %v", name, s.Approvals, err)
		}
	}
}

func TestGitLabMergeAndFind(t *testing.T) {
	var sent any
	reads, after := 0, "merged"
	f := answers(t, "gitlab", m{
		"GET " + mrPath: func(m) (int, any) {
			if reads++; reads < 3 {
				return 200, gitlabMR(m{"detailed_merge_status": "checking"})
			}
			return 200, gitlabMR(nil)
		},
		"GET " + mrPath + "/approvals": m{},
		"GET " + mrPath + "/reviewers": []m{},
		"PUT " + mrPath + "/merge":     func(in m) (int, any) { sent = in["sha"]; return 200, gitlabMR(m{"state": after}) },
		"GET /projects/g%2Fsub%2Fp/merge_requests": []m{gitlabMR(m{"iid": 9, "source_project_id": 2}), gitlabMR(m{"iid": 4, "state": "closed"}),
			gitlabMR(m{"iid": 3, "state": "locked"})},
		"GET /projects/g%2Fsub%2Fp/merge_requests/4": gitlabMR(m{"iid": 4, "state": "closed"}),
		"GET /projects/g%2Fsub%2Fp/merge_requests/3": gitlabMR(m{"iid": 3, "state": "locked"}),
		"GET /projects/g%2Fsub%2Fp":                  m{"default_branch": "main", "permissions": m{"group_access": m{"access_level": 20}}},
	})
	if _, err := f.State(t.Context(), "g/sub/p", "1"); err != nil { // everybody who merges asks for the state first
		t.Fatal(err)
	}
	reads = 0
	if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); err != nil || sent != shaA || reads != 4 { // three for the check, and one after the wait
		t.Error("the merge must wait for GitLab's check and send the judged head:", err, sent, reads)
	}
	after = "opened"
	if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); err == nil {
		t.Error("GitLab did not merge, but the call succeeded")
	}
	if r, err := f.Find(t.Context(), "g/sub/p", "main", "b"); err != nil || r.ID != "3" {
		t.Error("want the open request of our own branch, not the fork's:", r, err)
	}
	if _, err := f.Base(t.Context(), "g/sub/p"); err == nil {
		t.Error("a Reporter may not push")
	}
}

// GitLab keeps an entry of its list until updated_at changes. A push while it still prepares the
// request does not change that, so the list went on with the old commit for minutes (GitLab CE 19.6).
func TestGitLabListIsOld(t *testing.T) {
	f := answers(t, "gitlab", m{
		"GET /projects/g%2Fsub%2Fp/merge_requests": []m{gitlabMR(nil)},
		"GET " + mrPath: gitlabMR(m{"sha": shaB}),
	})
	if r, err := f.Find(t.Context(), "g/sub/p", "main", "b"); err != nil || r.Head != shaB {
		t.Error("want the commit of the request itself, not of the list:", r, err)
	}
}

// The owner of a repo can have a fork of it, so owner:branch alone does not name our branch.
func TestGitHubForkOfTheSameOwner(t *testing.T) {
	pull := func(n int, repo any) m { return m{"number": n, "state": "open", "head": m{"sha": shaA, "repo": repo}} }
	f := answers(t, "github", m{"GET /repos/o/a/pulls": []m{pull(5, m{"full_name": "o/a-fork"}), pull(4, nil), pull(3, m{"full_name": "O/a"})}})
	if r, err := f.Find(t.Context(), "o/a", "main", "b"); err != nil || r.ID != "3" {
		t.Error(r, err)
	}
}

const pullPath = "/repos/o/a/pulls/1"

func TestGiteaCI(t *testing.T) {
	status := func(s string, n int) (out []m) {
		for range n {
			out = append(out, m{"status": s, "context": "c", "description": strings.Repeat("x", 100) + token + strings.Repeat("y", 16<<10-10)})
		}
		return
	}
	for name, c := range map[string]struct {
		statuses []m
		want     string
	}{
		"none":                     {nil, "none"},
		"passed":                   {status("success", 1), "passed"},
		"failure on a later page":  {append(status("success", 60), status("failure", 1)...), "failed"},
		"pending on a later page":  {append(status("success", 60), status("pending", 1)...), "pending"},
		"one job skipped":          {append(status("success", 1), status("skipped", 1)...), "passed"},
		"skipped proves nothing":   {status("skipped", 1), "none"},
		"an unknown word is no OK": {status("odd", 1), "failed"},
	} {
		f := answers(t, "gitea", m{"GET " + pullPath: m{"number": 1, "state": "open", "head": m{"sha": shaA}}, "GET " + pullPath + "/reviews": []m{}, "GET /repos/o/a/assignees": []m{},
			"GET /repos/o/a/commits/" + shaA + "/status": func(page string) any {
				from := min(50*int(page[0]-'1'), len(c.statuses))
				return m{"state": "success", "statuses": c.statuses[from:min(from+50, len(c.statuses))]}
			}})
		if s, err := f.State(t.Context(), "o/a", "1"); err != nil || s.CI != c.want || (c.want == "failed") != (s.CILog != "") || strings.Contains(s.CILog, token[len(token)-6:]) {
			t.Errorf("%s: got %q %q, want %q: %v", name, s.CI, s.CILog, c.want, err)
		}
	}
}

func TestGiteaApprovalsAndMerge(t *testing.T) {
	review := func(user string, extra m) m {
		out := m{"state": "APPROVED", "official": true, "commit_id": shaA, "user": m{"login": user}}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	var sent any
	f := answers(t, "gitea", m{"GET " + pullPath: m{"number": 1, "state": "open", "head": m{"sha": shaA}}, "GET /repos/o/a/commits/" + shaA + "/status": m{},
		"GET /repos/o/a/assignees": []m{{"login": "ann"}, {"login": "bob"}, {"login": "cy"}, {"login": "dee"}, {"login": "eve"}, {"login": "fay"}},
		"GET " + pullPath + "/reviews": []m{review("ann", nil), review("bob", m{"stale": true}), review("cy", m{"commit_id": shaB}), review("dee", m{"dismissed": true}),
			review("eve", nil), review("eve", m{"state": "REQUEST_CHANGES"}), review("fay", m{"official": false}), review("lost-access", nil)},
		"GET /repos/o/a":              m{"allow_squash_merge": true},
		"POST " + pullPath + "/merge": func(in m) (int, any) { sent = in; return 200, nil }})
	if s, err := f.State(t.Context(), "o/a", "1"); err != nil || !slices.Equal(s.Approvals, []string{"ann"}) {
		t.Error("want ann only:", s.Approvals, err)
	}
	if err := f.Merge(t.Context(), "o/a", "1", shaA); err != nil || sent.(m)["head_commit_id"] != shaA || sent.(m)["Do"] != "squash" {
		t.Error(err, sent)
	}
}

// The credential stays with the forge: no redirect is followed, by the API client or by git.
func TestCredentialStaysHere(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer other.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 302) }))
	defer s.Close()
	f := connect(t, "gitlab", s.URL, token)
	if _, err := f.Base(t.Context(), "g/p"); err == nil || hit {
		t.Error("the redirect was followed", err)
	}
	remote, env, secrets := f.Remote("g/p")
	if strings.Contains(remote, token) || len(secrets) != 2 || !slices.Contains(env, "GIT_CONFIG_KEY_0=http."+s.URL+"/.extraHeader") ||
		!slices.Contains(env, "GIT_CONFIG_KEY_1=http.followRedirects") || !slices.Contains(env, "GIT_CONFIG_VALUE_1=false") {
		t.Error(remote, env)
	}
}

// A write is never sent twice, because the first one may have worked.
func TestOnlyReadsAreRepeated(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if calls++; calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		w.Write([]byte(`{"default_branch":"main","permissions":{"project_access":{"access_level":30}}}`))
	}))
	defer s.Close()
	f := connect(t, "gitlab", s.URL, token)
	if b, err := f.Base(t.Context(), "g/p"); err != nil || b != "main" || calls != 2 {
		t.Error(b, err, calls)
	}
	calls = 0
	if _, err := f.Open(t.Context(), ports.OpenIn{Repo: "g/p", Base: "main", Branch: "b", Title: "T"}); err == nil || calls != 1 {
		t.Error(err, calls)
	}
}

func TestLocate(t *testing.T) {
	for _, c := range []struct{ typ, web, link, repo string }{
		{"gitlab", "https://git.example.com:443", "https://git.example.com/g/s/p/-/merge_requests/1", "g/s/p"},
		{"gitlab", "https://Git.Example.com", "https://git.example.com/g/p/-/merge_requests/1", "g/p"},
		{"gitlab", "https://git.example.com:8443/gitlab", "https://git.example.com:8443/gitlab/g/p/-/merge_requests/1", "g/p"},
		{"github", "", "https://github.com/acme/pull/pull/1", "acme/pull"},
		{"gitlab", "https://git.example.com:8443", "https://git.example.com/g/p/-/merge_requests/1", ""},
		{"gitlab", "https://git.example.com", "https://git.example.com.evil.org/g/p/-/merge_requests/1", ""},
	} {
		if repo, id, err := connect(t, c.typ, c.web, token).locate(c.link); repo != c.repo || (err == nil) != (id == "1") {
			t.Error(c, repo, id, err)
		}
	}
}

// Merge decides on its own, before the forge is asked: no merge call may leave.
func TestMergeRefusesBeforeItCalls(t *testing.T) {
	pull := m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "clean", "head": m{"sha": shaA}}
	calls, notReady := 0, 0
	a := m{"GET /repos/o/a": m{"allow_merge_commit": true}, "GET /repos/o/a/commits/" + shaA + "/check-runs": m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{},
		"GET /repos/o/a/pulls/1/reviews": []m{}, "PUT /repos/o/a/pulls/1/merge": func(m) (int, any) {
			if calls++; notReady > 0 {
				notReady--
				return 405, m{"message": "not mergeable"}
			}
			return 200, m{"merged": true}
		}}
	f := answers(t, "github", a)
	try := func(id, head string, change m) error {
		p := m{}
		for _, x := range []m{pull, change} {
			for k, v := range x {
				p[k] = v
			}
		}
		a["GET /repos/o/a/pulls/1"], calls = p, 0
		return f.Merge(t.Context(), "o/a", id, head)
	}
	for name, err := range map[string]error{
		"another head": try("1", shaB, nil), "no head": try("1", "", m{"head": m{"sha": ""}}), "short head": try("1", "aaaa", m{"head": m{"sha": "aaaa"}}),
		"closed": try("1", shaA, m{"state": "closed"}), "no number": try("x", shaA, nil), "path": try("1/../2", shaA, nil), "zero": try("0", shaA, nil),
		"GitHub never finishes its check": try("1", shaA, m{"mergeable": nil}),
	} {
		if err == nil || calls != 0 {
			t.Error(name, err, calls)
		}
	}
	if notReady = 2; try("1", shaA, nil) != nil || calls != 3 {
		t.Error("control: a refusal while the forge calculates is no end", calls)
	}
	if notReady = 100; try("1", shaA, nil) == nil || calls != 11 {
		t.Error("it must give up at some point", calls)
	}
	for text, refused := range map[string]bool{"not mergeable": true, "Please try again later": false} {
		a["PUT /repos/o/a/pulls/1/merge"] = func(m) (int, any) { calls++; return 405, m{"message": text} }
		if err := try("1", shaA, nil); err == nil || errors.Is(err, ports.ErrRefused) != refused || calls != 11 {
			t.Errorf("%q after %d calls: %v", text, calls, err)
		}
	}
	a["PUT /repos/o/a/pulls/1/merge"] = m{"merged": false}
	if !errors.Is(try("1", shaA, nil), ports.ErrRefused) {
		t.Error("GitHub did not merge, but the call succeeded")
	}
}

// The forge can make Merge wait, because it still calculates. What was judged before the wait is old then.
func TestAWaitReadsTheChecksAgain(t *testing.T) {
	const pull, commit = "/repos/o/a/pulls/1", "/repos/o/a/commits/"
	check := func(name, conclusion string) m {
		return m{"name": name, "status": "completed", "conclusion": conclusion}
	}
	type world struct {
		checks  []m
		reviews []m
		broken  bool
		base    string
	}
	for name, c := range map[string]struct {
		during func(w *world)
		why    string // "" for a merge
	}{
		"nothing":                {func(*world) {}, ""},
		"a check turns red":      {func(w *world) { w.checks[0] = check("ci", "failure") }, "the CI is failed"},
		"a check runs again":     {func(w *world) { w.checks[0] = m{"name": "ci", "status": "in_progress"} }, "the CI is pending"},
		"a new check, and green": {func(w *world) { w.checks = append(w.checks, check("late", "success")) }, "late"},
		"another check instead":  {func(w *world) { w.checks[0] = check("other", "success") }, "other"},
		"a check is gone":        {func(w *world) { w.checks = w.checks[:1] }, "lint"},
		"all checks are gone":    {func(w *world) { w.checks = nil }, "the CI is none"},
		"another target branch":  {func(w *world) { w.base = "release" }, "target branch"},
		"nobody can read them":   {func(w *world) { w.broken = true }, "cannot be read again"},
		"somebody asks for changes": {func(w *world) {
			w.reviews = []m{{"state": "CHANGES_REQUESTED", "commit_id": shaA, "user": m{"login": "ann"}}}
		}, "ann asked for changes"},
	} {
		for _, way := range []string{"mergeable is not known", "405", "no wait"} {
			w := &world{checks: []m{check("ci", "success"), check("lint", "success")}, reviews: []m{}, base: "main"}
			asked, merges, wait, known := 0, 0, 2, true
			p := func() m {
				out := m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "clean", "head": m{"sha": shaA}, "base": m{"ref": w.base}}
				if !known {
					out["mergeable"] = nil
				}
				return out
			}
			f := answers(t, "github", m{"GET /repos/o/a": m{"allow_merge_commit": true},
				"GET " + pull: func(m) (int, any) {
					if way == "mergeable is not known" && !known {
						if wait--; wait == 0 {
							known = true
							c.during(w)
						}
					}
					return 200, p()
				},
				"GET " + commit + shaA + "/check-runs": func(m) (int, any) {
					if asked++; w.broken {
						return 500, m{}
					}
					return 200, m{"total_count": len(w.checks), "check_runs": w.checks}
				},
				"GET " + commit + shaA + "/status":            m{"statuses": []m{}},
				"GET " + pull + "/reviews":                    func(m) (int, any) { return 200, w.reviews },
				"GET /repos/o/a/collaborators/ann/permission": m{"permission": "write"},
				"PUT " + pull + "/merge": func(m) (int, any) {
					if merges++; way == "405" && merges == 1 {
						c.during(w)
						return 405, m{"message": "still calculating"}
					}
					return 200, m{"merged": true}
				}})
			st, err := f.State(t.Context(), "o/a", "1")
			if err != nil || st.CI != "passed" {
				t.Fatal("setup:", st, err)
			}
			known, asked = way != "mergeable is not known", 0
			err = f.Merge(t.Context(), "o/a", "1", shaA)
			if way == "no wait" {
				if err != nil || asked != 0 || merges != 1 {
					t.Errorf("control: %v, asked for the checks %d times, %d merges", err, asked, merges)
				}
				continue
			}
			if c.why == "" {
				if err != nil {
					t.Errorf("control, %s: %v", way, err)
				}
				continue
			}
			if tried := merges - map[string]int{"405": 1}[way]; err == nil || tried != 0 || !strings.Contains(err.Error(), c.why) || !errors.Is(err, ports.ErrNotAsked) {
				t.Errorf("%s, %s: %d merges, %v", name, way, tried, err)
			}
		}
	}
}

// A busy forge makes every question wait and come again. Before a merge that would be a wait too, so Merge does not
// wait there: the next look reads the checks anew.
func TestMergeDoesNotWaitForABusyForge(t *testing.T) {
	const pull = "/repos/o/a/pulls/1"
	for busy, want := range map[string]int{"GET " + pull: 0, "GET /repos/o/a": 0, "nothing": 1} { // the last one is the control
		merges := 0
		a := m{"GET /repos/o/a": m{"allow_merge_commit": true}, "GET " + pull: m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "clean", "head": m{"sha": shaA}},
			"PUT " + pull + "/merge": func(m) (int, any) { merges++; return 200, m{"merged": true} }}
		if ok, there := a[busy]; there {
			first := true
			a[busy] = func(m) (int, any) {
				if first {
					first = false
					return 503, m{}
				}
				return 200, ok
			}
		}
		err := answers(t, "github", a).Merge(t.Context(), "o/a", "1", shaA)
		if merges != want || (err == nil) != (want == 1) || errors.Is(err, ports.ErrRefused) {
			t.Errorf("%s is busy: %d merges, %v", busy, merges, err)
		}
	}
}

func TestGitHubCI(t *testing.T) {
	run := func(status, conclusion string, n int) (out []m) {
		for range n {
			out = append(out, m{"name": "job", "status": status, "conclusion": conclusion})
		}
		return
	}
	for name, c := range map[string]struct {
		runs   []m
		status m
		want   string
	}{
		"none":                    {nil, nil, "none"},
		"passed":                  {run("completed", "success", 1), nil, "passed"},
		"running":                 {append(run("completed", "success", 1), run("in_progress", "", 1)...), nil, "pending"},
		"skipped proves nothing":  {run("completed", "skipped", 2), nil, "none"},
		"timed out":               {run("completed", "timed_out", 1), nil, "failed"},
		"failure on page 2":       {append(run("completed", "success", 100), run("completed", "failure", 1)...), nil, "failed"},
		"old status passed":       {nil, m{"state": "success", "total_count": 1}, "passed"},
		"old status pending":      {run("completed", "success", 1), m{"state": "pending", "total_count": 1}, "pending"},
		"old status failed":       {run("completed", "success", 1), m{"state": "failure", "total_count": 1}, "failed"},
		"pending without any job": {run("completed", "success", 1), m{"state": "pending", "total_count": 0}, "passed"},
	} {
		commit := "GET /repos/o/a/commits/" + shaA
		f := answers(t, "github", m{"GET /repos/o/a/pulls/1": m{"number": 1, "state": "open", "head": m{"sha": shaA}}, "GET /repos/o/a/pulls/1/reviews": []m{},
			commit + "/status": c.status, commit + "/check-runs": func(page string) any {
				from := min(100*int(page[0]-'1'), len(c.runs))
				return m{"check_runs": c.runs[from:min(from+100, len(c.runs))]}
			}})
		if s, err := f.State(t.Context(), "o/a", "1"); err != nil || s.CI != c.want {
			t.Errorf("%s: got %q, want %q: %v", name, s.CI, c.want, err)
		}
	}
}

// Half a list of checks can hide the one that failed.
func TestGitHubHalfAListOfChecks(t *testing.T) {
	good := m{"name": "job", "status": "completed", "conclusion": "success"}
	for total, want := range map[int]string{1: "passed", 2: ""} {
		commit := "GET /repos/o/a/commits/" + shaA
		f := answers(t, "github", m{"GET /repos/o/a/pulls/1": m{"number": 1, "state": "open", "head": m{"sha": shaA}}, "GET /repos/o/a/pulls/1/reviews": []m{},
			commit + "/status": m{}, commit + "/check-runs": m{"total_count": total, "check_runs": []m{good}}})
		if s, err := f.State(t.Context(), "o/a", "1"); (err == nil) != (want != "") || s.CI != want {
			t.Errorf("1 of %d checks: %q, %v", total, s.CI, err)
		}
	}
}

func TestGitHubDismissedReview(t *testing.T) {
	review := func(state string) m { return m{"state": state, "commit_id": shaA, "user": m{"login": "ann"}} }
	for state, want := range map[string]int{"DISMISSED": 0, "CHANGES_REQUESTED": 0, "COMMENTED": 1} {
		f := answers(t, "github", m{"GET /repos/o/a/pulls/1": m{"number": 1, "state": "open", "head": m{"sha": shaA}},
			"GET /repos/o/a/pulls/1/reviews":                 []m{review("APPROVED"), review(state)},
			"GET /repos/o/a/commits/" + shaA + "/check-runs": m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{},
			"GET /repos/o/a/collaborators/ann/permission": m{"permission": "write"}})
		if s, err := f.State(t.Context(), "o/a", "1"); err != nil || len(s.Approvals) != want {
			t.Error(state, s.Approvals, err)
		}
	}
}

func TestReadersMayNotPush(t *testing.T) {
	for _, typ := range []string{"github", "gitea"} {
		for _, push := range []bool{false, true} {
			f := answers(t, typ, m{"GET /repos/o/a": m{"default_branch": "main", "permissions": m{"push": push}}})
			if _, err := f.Base(t.Context(), "o/a"); (err == nil) != push {
				t.Error(typ, push, err)
			}
		}
	}
}

// A list that is too long is an error. A part of it could miss the request of a ticket.
func TestEndlessList(t *testing.T) {
	f := answers(t, "github", m{"GET /repos/o/a/pulls": func(string) any { return []m{{"number": 1}} }})
	if _, err := f.Find(t.Context(), "o/a", "main", "b"); err == nil || errors.Is(err, ports.ErrNotFound) {
		t.Error(err)
	}
}

func TestGiteaMergedIsNotClosed(t *testing.T) {
	f := answers(t, "gitea", m{"GET " + pullPath: m{"number": 1, "state": "closed", "merged": true, "head": m{"sha": shaA}}, "GET " + pullPath + "/reviews": []m{},
		"GET /repos/o/a/assignees": []m{}, "GET /repos/o/a/commits/" + shaA + "/status": m{}})
	if s, err := f.State(t.Context(), "o/a", "1"); err != nil || s.State != "merged" {
		t.Error(s, err)
	}
}

// A draft is marked in the way of each forge, and Merge refuses it before it asks the forge.
func TestDraft(t *testing.T) {
	long := strings.Repeat("x", 300)
	for typ, c := range map[string]struct {
		open, get, merge string
		one              m
		marked           func(in m) bool
	}{
		"github": {"/repos/o/a/pulls", "/repos/o/a/pulls/1", "PUT /repos/o/a/pulls/1/merge", m{"number": 1, "state": "open", "mergeable": true, "mergeable_state": "clean", "head": m{"sha": shaA}},
			func(in m) bool { return in["draft"] == true }},
		"gitlab": {"/projects/o%2Fa/merge_requests", "/projects/o%2Fa/merge_requests/1", "PUT /projects/o%2Fa/merge_requests/1/merge", gitlabMR(nil),
			func(in m) bool { return strings.HasPrefix(in["title"].(string), "Draft: x") }},
		"gitea": {"/repos/o/a/pulls", pullPath, "POST " + pullPath + "/merge", m{"number": 1, "state": "open", "head": m{"sha": shaA}},
			func(in m) bool { return strings.HasPrefix(in["title"].(string), "WIP: x") }},
	} {
		for _, draft := range []bool{false, true} { // false is the control
			var in m
			merges := 0
			c.one["draft"] = draft
			f := answers(t, typ, m{"POST " + c.open: func(got m) (int, any) { in = got; return 201, c.one }, "GET " + c.get: c.one, "GET /repos/o/a": m{},
				c.merge: func(m) (int, any) { merges++; return 200, m{"merged": true, "state": "merged"} }})
			r, err := f.Open(t.Context(), ports.OpenIn{Repo: "o/a", Base: "main", Branch: "b", Title: long, Draft: draft})
			if err != nil || c.marked(in) != draft || len([]rune(in["title"].(string))) > 255 {
				t.Error(typ, draft, in, err)
			}
			if err := f.Merge(t.Context(), "o/a", r.ID, shaA); (err == nil) == draft || (merges == 0) != draft {
				t.Error(typ, "draft:", draft, "merge calls:", merges, err)
			}
		}
	}
}

// CommitCI judges a commit without a request, for example on main after a merge. Only a real
// failure may be called one, because a revert can follow.
func TestCommitCI(t *testing.T) {
	// After a fast-forward the commit has the pipelines of the request too. Only those of main count.
	last := func(status string) m {
		return m{"GET /projects/o%2Fa/repository/commits/" + shaA: m{"last_pipeline": m{"id": 4, "sha": shaA, "ref": "b", "status": "running", "web_url": "http://ci/4"}},
			"GET /projects/o%2Fa": m{"default_branch": "main"},
			"GET /projects/o%2Fa/pipelines": []m{{"id": 4, "sha": shaA, "ref": "b", "status": "running", "web_url": "http://ci/4"},
				{"id": 3, "sha": shaA, "ref": "main", "status": status, "web_url": "http://ci/3"}, {"id": 2, "sha": shaA, "ref": "main", "status": "manual", "web_url": "http://ci/2"}}}
	}
	commit := "GET /repos/o/a/commits/" + shaA
	runs := func(conclusion string) m {
		return m{commit + "/check-runs": m{"check_runs": []m{{"name": "a", "status": "completed", "conclusion": "success"}, {"name": "b", "status": "completed", "conclusion": conclusion}}}, commit + "/status": m{}}
	}
	statuses := func(status string, why ...string) m {
		return m{commit + "/status": func(page string) any {
			if page > "1" {
				return m{}
			}
			return m{"statuses": []m{{"status": status, "context": "test", "description": strings.Join(why, "")}}}
		}}
	}
	for _, c := range []struct {
		typ     string
		answers m
		want    string
	}{
		{"gitlab", last("success"), "passed"}, {"gitlab", last("failed"), "failed"}, {"gitlab", last("running"), "pending"},
		{"gitlab", last("canceled"), "none"}, {"gitlab", last("skipped"), "none"},
		{"gitlab", m{"GET /projects/o%2Fa/repository/commits/" + shaA: m{}, "GET /projects/o%2Fa": m{"default_branch": "main"},
			"GET /projects/o%2Fa/pipelines": []m{{"id": 4, "sha": shaA, "ref": "b", "status": "success"}}}, "none"},
		{"github", runs("success"), "passed"}, {"github", runs("failure"), "failed"}, {"github", runs("cancelled"), "none"},
		{"gitea", statuses("success"), "passed"}, {"gitea", statuses("failure"), "failed"}, {"gitea", statuses("pending"), "pending"}, {"gitea", statuses("skipped"), "none"},
		{"gitea", statuses("failure", "Has been cancelled"), "none"},
	} {
		c.answers["GET /projects/o%2Fa/pipelines/3/jobs"] = []m{}
		state, link, err := answers(t, c.typ, c.answers).CommitCI(t.Context(), "o/a", shaA)
		if err != nil || state != c.want || !strings.HasPrefix(link, "http") {
			t.Errorf("%s, want %s: %q %q %v", c.typ, c.want, state, link, err)
		}
	}
	if log, err := answers(t, "gitea", statuses("failure", "Failing after 3s")).CommitLog(t.Context(), "o/a", shaA); err != nil || log != "test: failure Failing after 3s\n" {
		t.Errorf("%q %v", log, err)
	}
	if _, _, err := answers(t, "github", m{}).CommitCI(t.Context(), "o/a", "main"); err == nil {
		t.Error("a branch name is no commit")
	}
	if _, _, err := answers(t, "gitlab", m{}).CommitCI(t.Context(), "o/a", shaA); err == nil {
		t.Error("an unknown commit has no result")
	}
}

// A forge that ignores the page number must not keep us asking for ever.
func TestStatusesWithoutAnEnd(t *testing.T) {
	asked := 0
	f := answers(t, "gitea", m{"GET /repos/o/a/commits/" + shaA + "/status": func(string) any {
		if asked++; asked > 300 {
			return m{} // the end of the test, not of the forge
		}
		return m{"statuses": []m{{"status": "success"}}}
	}})
	if _, _, err := f.CommitCI(t.Context(), "o/a", shaA); err == nil || asked > 101 {
		t.Errorf("asked %d times: %v", asked, err)
	}
}

// The answer to a merge can get lost. Then the state of the request decides.
// Only what the forge says about the request is a refusal. A forge that is away or busy says nothing about it.
func TestWhatIsARefusal(t *testing.T) {
	for name, c := range map[string]struct {
		answer  func(m) (int, any)
		refused bool
	}{
		"a conflict":            {func(m) (int, any) { return 409, m{} }, true},
		"no right to merge":     {func(m) (int, any) { return 403, m{"message": "not allowed"} }, true},
		"not mergeable":         {func(m) (int, any) { return 422, m{} }, true},
		"it stays open":         {func(m) (int, any) { return 200, m{"state": "opened"} }, true},
		"gone":                  {func(m) (int, any) { return 404, m{} }, true},
		"it took too long":      {func(m) (int, any) { return 408, m{} }, false},
		"too many calls":        {func(m) (int, any) { return 429, m{} }, false},
		"too many calls as 403": {func(m) (int, any) { return 403, m{"message": "You have exceeded a secondary rate limit"} }, false},
		"broken":                {func(m) (int, any) { return 500, m{} }, false},
		"away":                  {func(m) (int, any) { return 503, m{} }, false},
		"cut":                   {func(m) (int, any) { panic(http.ErrAbortHandler) }, false},
	} {
		f := answers(t, "gitlab", m{"GET " + mrPath: gitlabMR(nil), "PUT " + mrPath + "/merge": c.answer})
		err := f.Merge(t.Context(), "g/sub/p", "1", shaA)
		if err == nil || errors.Is(err, ports.ErrRefused) != c.refused || strings.Contains(err.Error(), "did not answer") == c.refused {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := answers(t, "gitlab", m{"GET " + mrPath: gitlabMR(m{"state": "closed"})})
	if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); !errors.Is(err, ports.ErrRefused) {
		t.Error("a closed request:", err)
	}
	f = answers(t, "gitlab", m{"GET " + mrPath: func(m) (int, any) { return 500, m{} }})
	if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); err == nil || errors.Is(err, ports.ErrRefused) {
		t.Error("a question before the merge has no answer:", err)
	}
}

// Somebody stops the factory in the middle of a merge. The forge has to finish what it began.
func TestStopDuringAMerge(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	one, calls := gitlabMR(nil), 0
	f := answers(t, "gitlab", m{"GET " + mrPath: one, "PUT " + mrPath + "/merge": func(m) (int, any) {
		calls++
		stop()
		time.Sleep(200 * time.Millisecond) // long enough for a caller that hangs up
		return 200, m{"state": "merged"}
	}})
	if err := f.Merge(ctx, "g/sub/p", "1", shaA); err != nil || calls != 1 {
		t.Errorf("%d calls: %v", calls, err)
	}
	if err := f.Merge(ctx, "g/sub/p", "1", shaA); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("a factory that stops began a merge: %d calls: %v", calls, err)
	}
}

func TestLostAnswerToAMerge(t *testing.T) {
	for _, merged := range []bool{true, false} {
		one := gitlabMR(nil)
		f := answers(t, "gitlab", m{"GET " + mrPath: one, "PUT " + mrPath + "/merge": func(m) (int, any) {
			if merged {
				one["state"] = "merged"
			}
			panic(http.ErrAbortHandler)
		}})
		if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); (err == nil) != merged {
			t.Error(merged, err)
		}
	}
	// A proxy before the forge gives up, and the forge goes on. A refusal is an answer, so nobody asks again.
	for code, want := range map[int]bool{502: true, 504: true, 500: true, 409: false} {
		one := gitlabMR(nil)
		f := answers(t, "gitlab", m{"GET " + mrPath: one, "PUT " + mrPath + "/merge": func(m) (int, any) {
			one["state"] = "merged"
			return code, m{}
		}})
		if err := f.Merge(t.Context(), "g/sub/p", "1", shaA); (err == nil) != want {
			t.Errorf("merged, and the answer is %d: %v", code, err)
		}
	}
}
