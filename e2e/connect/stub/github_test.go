package stub

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestStrictAnswers(t *testing.T) {
	g := NewGitHub(t)
	g.Commit("o/a", "main", map[string]string{"a": "1"})
	head := g.Commit("o/a", "b", map[string]string{"a": "2"})
	g.Commit("o/a", "c", map[string]string{"a": "3"})
	g.Commit("o/a", "d", map[string]string{"d": "4"})
	g.Git("o/a", "branch", "same", "main")
	g.Issues["o/a"] = []Issue{
		{Number: 1, Title: "t", Author: "ann", Labels: []string{"factory"}, State: "open"},
		{Number: 2, State: "open", Deleted: true},
	}

	send := func(method, path, body string, header ...string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(method, g.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+g.Token)
		for i := 0; i < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, string(b)
	}

	const repo = "/api/v3/repos/o/a"
	search := func(q string) string {
		return "/api/v3/search/issues?q=" + strings.NewReplacer(" ", "+", `"`, "%22").Replace(q)
	}
	graph := func(most, number string) string {
		return `{"query":"userContentEdits( timelineItems(","variables":{"owner":"o","name":"a","most":` + most + `,"number":` + number + `}}`
	}
	// Each case runs on the state that the cases before it left.
	for _, c := range []struct {
		name, method, path, body string
		header                   []string
		code                     int
		want                     string // a part of the answer
	}{
		{"new version", "GET", repo, "", []string{"X-GitHub-Api-Version", "2026-03-10"}, 400, "not a supported version"},
		{"old version", "GET", repo, "", []string{"X-GitHub-Api-Version", "2022-11-28"}, 200, ""},

		{"no title", "POST", repo + "/pulls", `{"head":"b","base":"main"}`, nil, 422, "title"},
		{"no base", "POST", repo + "/pulls", `{"head":"b","base":"nope","title":"T"}`, nil, 422, "base is not a branch"},
		{"no commits", "POST", repo + "/pulls", `{"head":"same","base":"main","title":"T"}`, nil, 422, "No commits"},
		{"draft", "POST", repo + "/pulls", `{"head":"b","base":"main","title":"T","draft":true}`, nil, 201, `"draft":true`},
		{"duplicate", "POST", repo + "/pulls", `{"head":"b","base":"main","title":"T"}`, nil, 422, `"errors":[{"code":"custom","message":"A pull request already exists`},
		{"ready", "POST", repo + "/pulls", `{"head":"c","base":"main","title":"T"}`, nil, 201, `"number":4`},
		{"conflicting", "POST", repo + "/pulls", `{"head":"d","base":"main","title":"T"}`, nil, 201, `"body":null`},
		{"merge draft", "PUT", repo + "/pulls/3/merge", `{"sha":"` + head + `"}`, nil, 405, ""},
		{"unknown method", "PUT", repo + "/pulls/4/merge", `{"merge_method":"octopus"}`, nil, 422, "merge_method"},
		{"mergeable unknown", "GET", repo + "/pulls/4", "", nil, 200, `"mergeable":null`},
		{"mergeable known", "GET", repo + "/pulls/4", "", nil, 200, `"mergeable":true`},
		{"merge", "PUT", repo + "/pulls/4/merge", `{"merge_method":"squash"}`, nil, 200, `"merged":true`},
		{"merge without conflict after base moved", "GET", repo + "/pulls/5", "", nil, 200, ""},
		{"merge moved", "PUT", repo + "/pulls/5/merge", "", nil, 200, `"merged":true`},
		{"merge conflict", "PUT", repo + "/pulls/3/merge", "", nil, 405, ""},
		{"pull is an issue", "GET", repo + "/issues/3", "", nil, 200, `"pull_request"`},

		{"comment without body", "POST", repo + "/issues/1/comments", `{}`, nil, 422, "body"},
		{"comment", "POST", repo + "/issues/1/comments", `{"body":"hello"}`, nil, 201, "hello"},
		{"comments", "GET", repo + "/issues/1/comments", "", nil, 200, "hello"},
		{"bad state", "PATCH", repo + "/issues/1", `{"state":"done"}`, nil, 422, "state"},
		{"close", "PATCH", repo + "/issues/1", `{"state":"closed","state_reason":"completed"}`, nil, 200, `"state":"closed"`},
		{"delete issue", "DELETE", repo + "/issues/1", "", nil, 404, ""},
		{"deleted issue", "GET", repo + "/issues/2", "", nil, 410, ""},
		{"absent label", "DELETE", repo + "/issues/1/labels/nope", "", nil, 404, ""},
		{"label", "DELETE", repo + "/issues/1/labels/Factory", "", nil, 200, "[]"},
		{"add label", "POST", repo + "/issues/1/labels", `{"labels":["x y"]}`, nil, 200, "x y"},
		{"repo labels", "GET", repo + "/labels", "", nil, 200, "x y"},

		{"unknown qualifier", "GET", search("repo:o/a is:issue colour:red"), "", nil, 422, "colour"},
		{"no kind", "GET", search("repo:o/a state:closed"), "", nil, 422, "is:issue"},
		{"search", "GET", search(`repo:o/a type:issue state:closed label:"x y"`), "", nil, 200, `"total_count":1`},
		{"search other label", "GET", search(`repo:o/a type:issue label:"x"`), "", nil, 200, `"total_count":0`},
		{"search milestone", "GET", search(`repo:o/a type:issue milestone:"v 1"`), "", nil, 200, `"total_count":0`},

		{"graphql too many", "POST", "/api/graphql", graph("101", "1"), nil, 200, `"errors"`},
		{"graphql no issue", "POST", "/api/graphql", graph("100", "9"), nil, 200, `"issue":null`},
		{"graphql", "POST", "/api/graphql", graph("100", "1"), nil, 200, `"totalCount":0`},
	} {
		code, _, got := send(c.method, c.path, c.body, c.header...)
		if code != c.code || !strings.Contains(got, c.want) {
			t.Errorf("%s: %d %s, want %d with %q", c.name, code, got, c.code, c.want)
		}
	}

	_, h, _ := send("GET", repo+"/issues/1", "")
	if code, _, _ := send("GET", repo+"/issues/1", "", "If-None-Match", h.Get("ETag")); code != 304 {
		t.Error("an unchanged issue:", code)
	}

	g.Limited = 1
	if code, h, got := send("GET", repo, ""); code != 403 || h.Get("Retry-After") != "1" || !strings.Contains(got, "secondary rate limit") {
		t.Error("limited:", code, got)
	}
	if code, _, _ := send("GET", repo, ""); code != 200 {
		t.Error("after the limit:", code)
	}

	checks := repo + "/commits/" + head + "/check-runs?per_page=500"
	for range 101 {
		g.Checks[head] = append(g.Checks[head], map[string]any{"name": "ci"})
	}
	var runs struct {
		Total int              `json:"total_count"`
		Runs  []map[string]any `json:"check_runs"`
	}
	_, _, got := send("GET", checks, "")
	if err := json.Unmarshal([]byte(got), &runs); err != nil || runs.Total != 101 || len(runs.Runs) != 100 {
		t.Error("a page holds 100 at most:", err, runs.Total, len(runs.Runs))
	}
	g.FineGrained = true
	if code, _, _ := send("GET", checks, ""); code != 403 {
		t.Error("check runs with a fine-grained token:", code)
	}
	if code, _, _ := send("GET", repo+"/commits/"+head+"/status", ""); code != 200 {
		t.Error("statuses with a fine-grained token:", code)
	}

	g.NoDrafts = true
	g.Commit("o/a", "e", map[string]string{"e": "5"})
	for body, want := range map[string]int{`{"head":"e","base":"main","title":"T","draft":true}`: 422, `{"head":"e","base":"main","title":"T"}`: 201} {
		if code, _, got := send("POST", repo+"/pulls", body); code != want {
			t.Error("without drafts:", code, got)
		}
	}

	g.Refused = map[string]int{"GET /repos/o/a": 404}
	if code, _, _ := send("GET", repo, ""); code != 404 {
		t.Error("refused:", code)
	}
}
