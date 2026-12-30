package connect

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itumor/proofmill/e2e/connect/stub"
)

// A repo with a dependency, and an update of it that renames what the repo uses.
var (
	withLib = map[string]string{
		"package.json":  "{\n  \"lib\": \"1.2.0\"\n}\n",
		"vendor/lib.sh": "mul() { echo $(($1 * $2)); }\n",
		"times.sh":      "#!/bin/sh\n. ./vendor/lib.sh\nmul \"$1\" \"$2\"\n",
		"test.sh":       code["test.sh"],
	}
	newLib = map[string]string{
		"package.json":  "{\n  \"lib\": \"1.3.0\"\n}\n",
		"vendor/lib.sh": "multiply() { echo $(($1 * $2)); }\n",
	}
)

// The planner names only the file of the repair. The writer repairs only a repo that has the update already.
const planOrRepair = `if [ -f PROMPT.md ]; then
cat > plan.json <<END
{"scope":"Use the new name of the function","changes":[{"repo":"REPO","files":["times.sh"]}],"risk_class":"code",
"acceptance_checks":[{"name":"unit test","command":"sh test.sh"}],"expected_result":"sh test.sh passes"}
END
elif grep -q '^multiply' vendor/lib.sh && grep -q 'mul is not found' /work/job/ticket.json; then sed -i 's/^mul /multiply /' times.sh; fi`

// botForge is a forge on which accounts open requests whose CI fails.
type botForge struct {
	conn        m
	token, repo string
	bot         string
	others      []string
	request     func(author, branch string) (id int, url string)
	pulls       func() []change
	head        func(branch string) string
	file        func(branch, path string) string
}

func githubBots(t *testing.T) botForge {
	g := stub.NewGitHub(t)
	const repo = "acme/app"
	g.Commit(repo, "main", withLib)
	api := &server{api: g.URL + "/api/v3", auth: "Bearer " + g.Token, client: http.DefaultClient}
	return botForge{conn: m{"type": "github", "url": g.URL}, token: g.Token, repo: repo, bot: "renovate[bot]", others: []string{"ann", "renovate-bot", "Renovate[bot]"},
		request: func(author, branch string) (int, string) {
			head := g.Commit(repo, branch, newLib)
			g.Checks[head] = []map[string]any{{"name": "test", "status": "completed", "conclusion": "failure", "output": m{"title": "failed", "summary": "mul is not found"}}}
			var p struct {
				Number int
				URL    string `json:"html_url"`
			}
			api.must(t, "POST", "/repos/"+repo+"/pulls", m{"base": "main", "head": branch, "title": "Bump lib from 1.2.0 to 1.3.0", "body": "Release notes: mul is multiply now"}, &p)
			g.Pulls[repo][len(g.Pulls[repo])-1].Author = author
			return p.Number, p.URL
		},
		pulls: func() (out []change) {
			for _, p := range g.Pulls[repo] {
				out = append(out, change{p.Number, p.HeadRef, p.Body, p.State})
			}
			return
		},
		head: func(branch string) string { return g.Git(repo, "rev-parse", "refs/heads/"+branch) },
		file: func(branch, path string) string { return g.Git(repo, "show", "refs/heads/"+branch+":"+path) + "\n" }}
}

func giteaBots(t *testing.T) botForge {
	s := startGitea(t)
	name := strings.TrimSpace(docker(t, "ps", "--filter", "publish="+s.url[strings.LastIndex(s.url, ":")+1:], "--format", "{{.Names}}"))
	repo := giteaRepo(t, s, "app")
	type content struct{ SHA, Content string }
	put := func(branch, path, text string) {
		t.Helper()
		in := m{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": "update " + path, "branch": branch}
		var old content
		if address := "/repos/" + repo + "/contents/" + path; s.call(t, "GET", address+"?ref="+branch, nil, &old) == 200 {
			in["sha"] = old.SHA
			s.must(t, "PUT", address, in, nil)
		} else {
			s.must(t, "POST", address, in, nil)
		}
	}
	for path, text := range withLib {
		if text != code[path] {
			put("main", path, text)
		}
	}
	f := botForge{conn: m{"type": "gitea", "url": s.url}, token: s.token, repo: repo, bot: "renovate-bot", others: []string{"ann", "renovate-b0t", "renovate"}} // no login has brackets here
	people := map[string]*server{}
	for _, who := range append(slices.Clone(f.others), f.bot) {
		people[who] = &server{api: s.api, auth: "token " + giteaUser(t, name, who), client: http.DefaultClient}
		s.must(t, "PUT", "/repos/"+repo+"/collaborators/"+who, m{"permission": "write"}, nil)
	}
	f.head = func(branch string) string {
		var b struct{ Commit struct{ ID string } }
		s.must(t, "GET", "/repos/"+repo+"/branches/"+branch, nil, &b)
		return b.Commit.ID
	}
	f.request = func(author, branch string) (int, string) {
		s.must(t, "POST", "/repos/"+repo+"/branches", m{"new_branch_name": branch, "old_branch_name": "main"}, nil)
		for path, text := range newLib {
			put(branch, path, text)
		}
		var p giteaPull
		people[author].must(t, "POST", "/repos/"+repo+"/pulls", m{"base": "main", "head": branch, "title": "Bump lib from 1.2.0 to 1.3.0", "body": "Release notes: mul is multiply now"}, &p)
		s.must(t, "POST", "/repos/"+repo+"/statuses/"+f.head(branch), m{"state": "failure", "context": "test", "description": "mul is not found"}, nil)
		return p.Number, p.URL
	}
	f.pulls = func() (out []change) {
		for _, p := range giteaPulls(t, s, repo) {
			out = append(out, change{p.Number, p.Head.Ref, p.Body, p.State})
		}
		return
	}
	f.file = func(branch, path string) string {
		var c content
		s.must(t, "GET", "/repos/"+repo+"/contents/"+path+"?ref="+branch, nil, &c)
		b, err := base64.StdEncoding.DecodeString(c.Content)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return f
}

// Feature 1: an update of a bot that breaks a test is repaired in a request of the factory.
func TestUpdatesOfBots(t *testing.T) {
	short(t)
	for name, start := range map[string]func(*testing.T) botForge{"github": githubBots, "gitea": giteaBots} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := start(t)
			f := fileFactory(t, b.conn, b.token, "", []string{b.repo}, strings.ReplaceAll(planOrRepair, "REPO", b.repo))
			model := m{"harness": "stub", "provider": "stub", "model": "s"}
			f.config["models"] = m{"planner": model, "writer": model}
			f.config["features"].(m)["sandbox"].(m)["proxy_image"] = worker
			look := func() {
				t.Helper()
				if out, err := f.run(t, "run"); err != nil {
					t.Fatal(err, out)
				}
			}
			mine := func() (out []change) {
				for _, p := range b.pulls() {
					if strings.HasPrefix(p.branch, "proofmill/") {
						out = append(out, p)
					}
				}
				return
			}

			for i, who := range b.others {
				b.request(who, "other-"+strconv.Itoa(i))
			}
			f.config["routes"].([]any)[0].(m)["bots"] = []string{b.bot}
			look()
			if n, _ := f.plans(t, ""); n != 0 || len(mine()) != 0 {
				t.Fatalf("other accounts made %d plans and %d requests", n, len(mine()))
			}

			id, url := b.request(b.bot, "renovate/lib")
			before := b.head("renovate/lib")
			delete(f.config["routes"].([]any)[0].(m), "bots")
			look()
			if n, _ := f.plans(t, ""); n != 0 || len(mine()) != 0 {
				t.Fatalf("without the setting there are %d plans and %d requests", n, len(mine()))
			}
			f.config["routes"].([]any)[0].(m)["bots"] = []string{b.bot}
			for range 3 {
				look()
			}
			own := mine()
			if n, _ := f.plans(t, ""); n != 1 || len(own) != 1 {
				t.Fatalf("three looks made %d plans and %d requests", n, len(own))
			}
			if own[0].branch != "proofmill/bot_"+jobName(b.repo, id) || !strings.Contains(own[0].body, url) {
				t.Errorf("the request is on %s and does not name %s:\n%s", own[0].branch, url, own[0].body)
			}
			for path, want := range map[string]string{"package.json": newLib["package.json"], "vendor/lib.sh": newLib["vendor/lib.sh"],
				"times.sh": strings.Replace(withLib["times.sh"], "\nmul ", "\nmultiply ", 1)} {
				if got := b.file(own[0].branch, path); got != want {
					t.Errorf("%s is %q", path, got)
				}
			}
			if after := b.head("renovate/lib"); after != before {
				t.Errorf("the branch of the bot moved from %s to %s", before, after)
			}
			if len(b.pulls()) != len(b.others)+2 {
				t.Errorf("%d requests on the forge", len(b.pulls()))
			}
		})
	}
}
