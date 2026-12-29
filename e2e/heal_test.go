package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bare is the ticket without a plan of a person.
var bare = ticket[:strings.Index(ticket, "plan:")]

// narrow makes a plan that forgets the file with the mistake, until it reads why that did not work.
const narrow = `import json, os, sys
q = json.load(sys.stdin)
f = "asked.json"
if sys.argv[1] == "start":
    json.dump(q["input"], open(f, "w"))
    print(json.dumps({"output": {"handle": "h"}}))
else:
    i = json.load(open(f))
    files = ["times.sh"] if "\"times.sh\" is outside the plan" in i.get("refused", "") else ["README.md"]
    print(json.dumps({"output": {"state": "succeeded", "plan": {"scope": "Multiply", "changes": [{"repo": i["repos"][0], "files": files}],
      "risk_class": "code", "acceptance_checks": [{"name": "unit test", "command": "sh test.sh"}], "expected_result": "sh test.sh passes"},
      "usage": {"input_tokens": 1, "output_tokens": 1, "usd": 0.01, "measured": True}}}))
`

// Jobs that used to wait for a person end without one, with the real binary, sandbox and forge.
func TestHeal(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)
	log := func(j *job) string {
		b, _ := os.ReadFile(filepath.Join(j.dir, "data", "audit.jsonl"))
		return string(b)
	}

	t.Run("a secret in the change", func(t *testing.T) {
		t.Parallel()
		repo, fake := "h"+random()[:8], "AKIA"+strings.Repeat("Q7", 8)
		s.newRepo(t, repo)
		script := `if grep -q 'Take the secret out' ../job/feedback.txt; then sed -i '/AKIA/d' times.sh; else sed -i 's/+/*/' times.sh; echo '# ` + fake + `' >> times.sh; fi`
		j := newJob(t, bin, s, repo, ticket, script, "limits: { repair_rounds: 3 }\n")
		out, err := j.run("run")
		branches, pulls := s.seen(t, repo)
		if err != nil || len(pulls) != 1 || len(branches) != 2 {
			t.Fatalf("want one request, got %d: %v %s", len(pulls), err, out)
		}
		if n := strings.Count(log(j), `"action":"recover"`); n != 1 || !strings.Contains(log(j), "AWS key (times.sh, line 3)") {
			t.Errorf("%d tries: %s", n, log(j))
		}
		if strings.Contains(log(j)+out+pulls[0].Body, fake) {
			t.Error("the value got into the log, the output or the request")
		}
		var commits []struct{ SHA string }
		if c := s.api(t, "GET", fmt.Sprintf("/repos/factory/%s/pulls/%d/commits", repo, pulls[0].Number), nil, &commits); c != 200 || len(commits) != 1 {
			t.Errorf("the branch has %d commits (%d), so an older one may hold the value", len(commits), c)
		}
	})

	t.Run("a plan that is too narrow", func(t *testing.T) {
		t.Parallel()
		repo := "h" + random()[:8]
		s.newRepo(t, repo)
		j := newJob(t, bin, s, repo, bare, fix, "  plan: { on: true, provider: \"exec:python3 -I planner.py\" }\nlimits: { repair_rounds: 3 }\n")
		os.WriteFile(filepath.Join(j.dir, "planner.py"), []byte(narrow), 0o600)
		out, err := j.run("run")
		if _, pulls := s.seen(t, repo); err != nil || len(pulls) != 1 {
			t.Fatalf("want one request, got %d: %v %s\n%s", len(pulls), err, out, log(j))
		}
		if strings.Count(log(j), `"action":"replan"`) != 1 || strings.Count(log(j), `"action":"plan"`) != 2 {
			t.Error("want one new plan:", log(j))
		}
	})

	t.Run("a ticket that somebody closes", func(t *testing.T) {
		t.Parallel()
		repo := "h" + random()[:8]
		s.newRepo(t, repo)
		var label, issue struct{ ID, Number int }
		if c := s.api(t, "POST", "/repos/factory/"+repo+"/labels", map[string]string{"name": "factory", "color": "#336699"}, &label); c != 201 {
			t.Fatal("label:", c)
		}
		if c := s.api(t, "POST", "/repos/factory/"+repo+"/issues", map[string]any{"title": "wrong", "body": "3 times 4 should be 12", "labels": []int{label.ID}}, &issue); c != 201 {
			t.Fatal("issue:", c)
		}
		j := newJob(t, bin, s, repo, bare, `echo "# try" >> times.sh`, "  plan: { on: true, provider: \"exec:python3 -I planner.py\" }\n")
		os.WriteFile(filepath.Join(j.dir, "planner.py"), []byte(narrow), 0o600)
		file := filepath.Join(j.dir, "factory.yaml")
		b, _ := os.ReadFile(file)
		text := strings.Replace(string(b), "connection: tickets", "connection: forge", 1)
		if text == string(b) {
			t.Fatal("factory.yaml has another form now")
		}
		os.WriteFile(file, []byte(text), 0o600)

		if out, err := j.run("run"); err == nil || !strings.Contains(log(j), `"action":"job.refused"`) {
			t.Fatalf("want a job that stops: %v %s", err, out)
		}
		stopped := func() string {
			out, err := j.run("results")
			if err != nil {
				t.Fatal(err, out)
			}
			return out
		}
		if out, err := j.run("after-merge"); err != nil || strings.Contains(log(j), `"action":"ticket.gone"`) || !strings.Contains(stopped(), "outside the plan") {
			t.Fatalf("the ticket is open, so the job needs a person: %v %s\n%s", err, out, stopped())
		}
		if c := s.api(t, "PATCH", fmt.Sprintf("/repos/factory/%s/issues/%d", repo, issue.Number), map[string]string{"state": "closed"}, nil); c != 201 {
			t.Fatal("close:", c)
		}
		if out, err := j.run("after-merge"); err != nil || strings.Count(log(j), `"action":"ticket.gone"`) != 1 {
			t.Fatalf("nobody saw that the ticket is closed: %v %s\n%s", err, out, log(j))
		}
		t.Log(stopped())
	})
}
