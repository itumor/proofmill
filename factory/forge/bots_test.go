package forge

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

// Each forge shows the same open requests: some of the bot, and some that only look like it.
func TestBotRequestsOfTheExactAccount(t *testing.T) {
	const bot = "renovate[bot]"
	type pull struct {
		author, ci string
		fork       bool
	}
	pulls := []pull{
		{author: bot, ci: "failed"},
		{author: bot, ci: "passed"},
		{author: bot, ci: "pending"},
		{author: bot, ci: "none"},
		{author: bot, ci: "canceled"},
		{author: bot, ci: "failed", fork: true},
		{author: "Renovate[bot]", ci: "failed"},
		{author: "renovate-bot", ci: "failed"},
		{author: "renovate[bot]x", ci: "failed"},
		{author: "renovate", ci: "failed"},
		{author: "renov\u0430te[bot]", ci: "failed"}, // a Cyrillic letter
		{author: "ann", ci: "failed"},
		{author: "", ci: "failed"},
		{author: "dependabot[bot]", ci: "failed"},
	}
	sha := func(i int) string {
		return strings.Repeat("0", 38) + string("0123456789"[(i+1)/10]) + string("0123456789"[(i+1)%10])
	}
	forges := map[string]func() (repo string, a m){
		"github": func() (string, m) {
			list, a := []m{}, m{}
			for i, p := range pulls {
				from := "o/a"
				if p.fork {
					from = "bot/a"
				}
				id := strconv.Itoa(i + 1)
				one := m{"number": i + 1, "state": "open", "html_url": "u" + id, "title": "Update x", "body": "notes", "base": m{"ref": "main"},
					"head": m{"ref": "renovate/x", "sha": sha(i), "repo": m{"full_name": from}}}
				if p.author != "" {
					one["user"] = m{"login": p.author}
				}
				run := map[string]m{"failed": {"id": 7, "name": "test", "status": "completed", "conclusion": "failure", "app": m{"slug": "github-actions"}}, "passed": {"status": "completed", "conclusion": "success"},
					"pending": {"status": "queued"}, "canceled": {"status": "completed", "conclusion": "cancelled"}}[p.ci]
				runs := []m{}
				if run != nil {
					runs = append(runs, run)
				}
				list, a["GET /repos/o/a/pulls/"+id] = append(list, one), one
				a["GET /repos/o/a/commits/"+sha(i)+"/check-runs"] = m{"check_runs": runs}
				a["GET /repos/o/a/commits/"+sha(i)+"/status"] = m{"state": "pending"}
			}
			a["GET /repos/o/a/pulls"], a["GET /repos/o/a/actions/jobs/7/logs"] = list, []byte("it broke with "+token)
			return "o/a", a
		},
		"gitea": func() (string, m) {
			list, a := []m{}, m{}
			for i, p := range pulls {
				from, id := 1, strconv.Itoa(i+1)
				if p.fork {
					from = 2
				}
				one := m{"number": i + 1, "state": "open", "html_url": "u" + id, "title": "Update x", "body": "notes", "base": m{"ref": "main", "repo_id": 1},
					"head": m{"ref": "renovate/x", "sha": sha(i), "repo_id": from}}
				if p.author != "" {
					one["user"] = m{"login": p.author}
				}
				status := map[string]m{"failed": {"status": "failure", "description": "it broke with " + token}, "passed": {"status": "success"}, "pending": {"status": "pending"},
					"canceled": {"status": "failure", "description": "Has been cancelled"}}[p.ci]
				list, a["GET /repos/o/a/pulls/"+id] = append(list, one), one
				a["GET /repos/o/a/commits/"+sha(i)+"/status"] = func(page string) any {
					if status == nil || page != "1" {
						return m{}
					}
					return m{"statuses": []m{status}}
				}
			}
			a["GET /repos/o/a/pulls"] = list
			return "o/a", a
		},
		"gitlab": func() (string, m) {
			base := "/projects/" + url.PathEscape("o/a")
			list, a := []m{}, m{"GET " + base + "/pipelines/9/jobs": []m{{"id": 7, "name": "test"}}, "GET " + base + "/jobs/7/trace": []byte("it broke with " + token)}
			for i, p := range pulls {
				from, id := 1, strconv.Itoa(i+1)
				if p.fork {
					from = 2
				}
				one := func(whole bool) m {
					out := m{"iid": i + 1, "state": "opened", "web_url": "u" + id, "title": "Update x", "description": "notes", "target_branch": "main", "source_branch": "renovate/x",
						"sha": sha(i), "source_project_id": from, "target_project_id": 1, "detailed_merge_status": "mergeable"}
					if p.author != "" {
						out["author"] = m{"username": p.author}
					}
					if status := map[string]string{"failed": "failed", "passed": "success", "pending": "running", "canceled": "canceled"}[p.ci]; whole && status != "" {
						out["head_pipeline"] = m{"id": 9, "sha": sha(i), "status": status}
					}
					return out
				}
				list, a["GET "+base+"/merge_requests/"+id] = append(list, one(false)), one(true) // the list has no pipeline
			}
			a["GET "+base+"/merge_requests"] = list
			return "o/a", a
		},
	}
	for typ, make := range forges {
		t.Run(typ, func(t *testing.T) {
			repo, a := make()
			f := answers(t, typ, a)
			got, err := f.BotRequests(t.Context(), repo, []string{bot, ""})
			if err != nil || len(got) != 1 {
				t.Fatalf("%d requests, want the first one only: %+v %v", len(got), got, err)
			}
			q := got[0]
			if !strings.Contains(q.CILog, "it broke with [token]") {
				t.Errorf("the log is missing or holds the token: %q", q.CILog)
			}
			q.CILog = ""
			if want := (ports.BotRequest{Request: ports.Request{ID: "1", URL: "u1", Head: sha(0)}, Author: bot, Title: "Update x", Body: "notes", Branch: "renovate/x", Base: "main"}); q != want {
				t.Errorf("%+v", q)
			}
			if got, err := f.BotRequests(t.Context(), repo, nil); err != nil || len(got) != 0 {
				t.Error("without an account:", got, err)
			}
			// Control: two bots, and one request that the forge does not show does not hide the other.
			for k := range a {
				if strings.HasSuffix(k, "s/1") {
					delete(a, k)
				}
			}
			got, err = f.BotRequests(t.Context(), repo, []string{bot, "dependabot[bot]"})
			if err == nil || len(got) != 1 || got[0].Author != "dependabot[bot]" {
				t.Errorf("%+v %v", got, err)
			}
		})
	}
}
