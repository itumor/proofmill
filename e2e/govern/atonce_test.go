package govern

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// The second model of these tests likes everything, so only the gates can stop a merge.
const reviewer = `import json, sys
q = json.load(sys.stdin)
if sys.argv[1] == "start":
    print(json.dumps({"output": {"handle": q["idempotency_key"]}}))
else:
    print(json.dumps({"output": {"state": "succeeded", "verdict": "approve", "model": "another-model", "findings": [],
      "usage": {"input_tokens": 1, "output_tokens": 1, "usd": 0, "measured": True}}}))
`

// The writer repairs the file that the ticket names, and writes a CI file when the ticket wants one.
const repair = `for f in a b; do if grep -q "repair $f.py" /work/job/ticket.json; then sed -i 's/+/*/' $f.py; fi; done
if grep -q WITHCI /work/job/ticket.json; then mkdir -p .gitea/workflows; echo 'on: push' > .gitea/workflows/ci.yml; fi`

// mender plans the ticket that the factory writes about a broken main branch. The others bring their plan along.
const mender = `import json, sys
q = json.load(sys.stdin)
if sys.argv[1] == "start":
    print(json.dumps({"output": {"handle": q["idempotency_key"]}}))
else:
    print(json.dumps({"output": {"state": "succeeded", "plan": {"scope": "Repair the branch", "risk_class": "code", "expected_result": "works",
      "changes": [{"repo": "REPO", "files": ["a.py"]}], "acceptance_checks": [{"name": "unit test", "command": "grep -q mended a.py"}]}}}))
`

// line is a project that merges at once, with its tickets and its code in one repo.
type line struct {
	*server
	t               *testing.T
	repo, full, dir string
	config          string
	label           int
	secondToken     string
}

// account is a person with an own login. Only a writer may push to the repo.
func (l *line) account(writer bool) *server {
	l.t.Helper()
	name := "u" + random()
	docker(l.t, "exec", l.name, "gitea", "admin", "user", "create", "--username", name, "--password", random()+random(),
		"--email", name+"@example.com", "--must-change-password=false")
	out := docker(l.t, "exec", l.name, "gitea", "admin", "user", "generate-access-token", "--username", name, "--scopes", "all", "--raw")
	if writer {
		if c := l.api(l.t, "PUT", "/repos/"+l.full+"/collaborators/"+name, map[string]string{"permission": "write"}, nil); c != 204 {
			l.t.Fatal("collaborator:", c)
		}
	}
	return &server{name: name, url: l.url, token: out[strings.LastIndexAny(out, "\n ")+1:]}
}

func newLine(t *testing.T) *line {
	t.Helper()
	s := gitea(t)
	own := *s // a test can give its line another program
	s = &own
	l := &line{server: s, t: t, repo: s.emptyRepo(t), dir: t.TempDir()}
	l.full = "factory/" + l.repo
	for _, f := range []string{"a", "b"} {
		s.file(t, l.repo, f+".py", "def times(x, y):\n    return x + y\n", "main", "")
	}
	var made struct{ ID int }
	if c := s.api(t, "POST", "/repos/"+l.full+"/labels", map[string]string{"name": "factory", "color": "#00aabb"}, &made); c != 201 {
		t.Fatal("label:", c)
	}
	l.label = made.ID
	os.WriteFile(filepath.Join(l.dir, "reviewer.py"), []byte(reviewer), 0o600)
	cmd, _ := json.Marshal([]string{"sh", "-c", repair})
	l.config = fmt.Sprintf(`version: 1
connections:
  code: { type: gitea, url: %q, token: "env:PROOFMILL_E2E_GITEA" }
routes:
  - from: { connection: code, labels: [factory] }
    to: { connection: code, repos: [%s] }
    autonomy: auto_now
features:
  sandbox: { on: true, provider: docker, image: %q, command: %s }
  review_agent: { on: true, provider: "exec:python3 -I reviewer.py" }
`, s.url, l.full, worker, cmd)
	l.save(l.config)
	return l
}

func (l *line) save(config string) {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join(l.dir, "factory.yaml"), []byte(config), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *line) text(file, extra string) string {
	files := file
	if strings.Contains(extra, "WITHCI") {
		files += ", .gitea/workflows/ci.yml"
	}
	return fmt.Sprintf("Please repair %s. %s\n\n```yaml\nproofmill-plan:\n  scope: Multiply instead of add\n  files: [%s]\n  risk_class: code\n  acceptance_checks:\n"+
		"    - { name: unit test, command: \"grep -q 'x [*] y' %s\" }\n  expected_result: the check passes\n```\n", file, extra, files, file)
}

// write makes a ticket, and the owner of the repo gives it the label.
func (l *line) write(author *server, text string) (n int) {
	l.t.Helper()
	var i struct{ Number int }
	if c := author.api(l.t, "POST", "/repos/"+l.full+"/issues", map[string]string{"title": "A wrong result", "body": text}, &i); c != 201 {
		l.t.Fatal("issue:", c)
	}
	// Gitea notes the label and the change of the ticket one after the other, in whole seconds. When a
	// second ends in between, the ticket looks changed after the label, and nothing merges it.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(1100 * time.Millisecond)))
	if c := l.api(l.t, "POST", fmt.Sprintf("/repos/%s/issues/%d/labels", l.full, i.Number), map[string][]int{"labels": {l.label}}, nil); c != 200 {
		l.t.Fatal("set the label:", c)
	}
	return i.Number
}

func (l *line) factory(args ...string) string {
	l.t.Helper()
	c := l.command(l.t, l.dir, args...)
	c.Env = append(c.Env, "PROOFMILL_E2E_SECOND="+l.secondToken)
	out, err := c.CombinedOutput()
	if err != nil {
		l.t.Logf("%s: %v: %s", args[0], err, out)
	}
	return string(out)
}

func (l *line) job(n int) string { return fmt.Sprintf("factory-%s-%d", l.repo, n) }

type merge struct {
	Number   int
	State    string
	Merged   bool
	MergedBy struct{ Login string } `json:"merged_by"`
	Commit   string                 `json:"merge_commit_sha"`
	Title    string
	Head     struct{ Ref, SHA string }
}

// request returns the one request of a job.
func (l *line) request(n int) merge {
	l.t.Helper()
	var all []merge
	if c := l.api(l.t, "GET", "/repos/"+l.full+"/pulls?state=all", nil, &all); c != 200 {
		l.t.Fatal("pulls:", c)
	}
	for _, p := range all {
		if p.Head.Ref == "proofmill/"+l.job(n) {
			return p
		}
	}
	l.t.Fatalf("%s has no request: %+v", l.job(n), all)
	return merge{}
}

func (l *line) ci(commit, state string) {
	l.t.Helper()
	if c := l.api(l.t, "POST", "/repos/"+l.full+"/statuses/"+commit, map[string]string{"state": state, "context": "ci"}, nil); c != 201 {
		l.t.Fatal("status:", c)
	}
}

// opened runs the job of each ticket, and the CI of its request passes.
func (l *line) opened(tickets ...int) {
	l.t.Helper()
	out := l.factory("run")
	for _, n := range tickets {
		if p := l.request(n); p.State != "open" {
			l.t.Fatalf("%+v: %s", p, out)
		} else {
			l.ci(p.Head.SHA, "success")
		}
	}
	l.factory("autonomy")
}

// last returns the detail of the newest record of a kind.
func (l *line) last(n int, action string) (detail string) {
	l.t.Helper()
	recs, err := audit.Read(audit.File(filepath.Join(l.dir, "data")))
	if err != nil {
		l.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action && (n == 0 || r.Job == l.job(n)) {
			detail = string(r.Detail)
		}
	}
	return detail
}

// until looks again and again, as run --watch does. The limit is a guard: a merge at once has a minute of quiet before it.
func (l *line) until(what string, ok func() bool) {
	l.t.Helper()
	for end := time.Now().Add(4 * time.Minute); ; time.Sleep(2 * time.Second) {
		out := l.factory("autonomy")
		if ok() {
			return
		}
		if time.Now().After(end) {
			l.t.Fatalf("never happened: %s\nheld: %s\n%s", what, l.last(0, "autonomy.held"), out)
		}
	}
}

// watch keeps a factory running until something has happened.
func (l *line) watch(ok func() bool) {
	l.t.Helper()
	c := l.command(l.t, l.dir, "run", "--watch", "--every", "1s")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		l.t.Fatal(err)
	}
	end := time.Now().Add(4 * time.Minute)
	for !ok() && time.Now().Before(end) {
		time.Sleep(time.Second)
	}
	done := ok()
	c.Process.Signal(os.Interrupt)
	c.Wait()
	if !done {
		l.t.Fatalf("it never happened while the factory kept running:\n%s", out.String())
	}
}

func (l *line) merges(n int) {
	l.t.Helper()
	l.until("the merge of "+l.job(n), func() bool { return l.request(n).Merged })
}

// stays proves that the factory holds a request back for this reason and did not merge it.
func (l *line) stays(n int, why string) {
	l.t.Helper()
	l.until("held back: "+why, func() bool {
		if l.request(n).Merged {
			l.t.Fatalf("merged, although %s", why)
		}
		return strings.Contains(l.last(n, "autonomy.held"), why)
	})
}

func TestMergeAtOnceOnGitea(t *testing.T) {
	t.Parallel()
	t.Run("a failure afterwards and undo", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		one, two := l.write(l.server, l.text("a.py", "")), l.write(l.account(true), l.text("b.py", ""))
		l.opened(one, two)
		l.until("the first merge", func() bool { return l.request(one).Merged || l.request(two).Merged })
		if l.request(two).Merged {
			one, two = two, one
		}
		first := l.last(one, "autonomy.merging")
		for _, want := range []string{"is not protected", "a second model reviewed it", "the CI of the forge passed for this commit: ci", "nobody asked for changes",
			"the text of the ticket is the one that stood there when the label was set", "no second account is configured", l.request(one).Head.SHA} {
			if !strings.Contains(first, want) {
				t.Errorf("the record does not say %q: %s", want, first)
			}
		}
		l.stays(two, "the CI of the main branch has not finished after the merge of "+l.job(one))
		l.ci(l.request(one).Commit, "failure")
		l.stays(two, "until an admin turns it on again: the CI of the main branch failed")
		if out := l.factory("--role", "admin", "merge-again", l.full); l.last(0, "autonomy.on") == "" {
			t.Fatal(out)
		}
		l.merges(two)

		out := l.factory("undo", l.job(two))
		var all []merge
		l.api(t, "GET", "/repos/"+l.full+"/pulls?state=open", nil, &all)
		if len(all) != 1 || all[0].Merged {
			t.Errorf("undo drafted %+v: %s", all, out)
		}
		if off := l.last(two, "autonomy.off"); !strings.Contains(off, "taken back") {
			t.Errorf("undo left merging at once on: %q %s", off, out)
		}
	})
	t.Run("a main branch that is green again", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		l.save(strings.Replace(l.config, "autonomy: auto_now", "auto_mode: true", 1))
		one, two := l.write(l.server, l.text("a.py", "")), l.write(l.server, l.text("b.py", ""))
		l.opened(one, two)
		l.until("the first merge", func() bool { return l.request(one).Merged || l.request(two).Merged })
		if l.request(two).Merged {
			one, two = two, one
		}
		l.ci(l.request(one).Commit, "failure")
		l.stays(two, "until the checks of the main branch pass again: the CI of the main branch failed")
		l.ci(l.request(one).Commit, "success")
		asked := filepath.Join(l.dir, "data", "asked.json")
		since := regexp.MustCompile(`"at":"[^"]*","commit":"` + l.request(one).Commit)
		l.watch(func() bool { b, _ := os.ReadFile(asked); return since.Match(b) })
		if on := l.last(0, "autonomy.on"); on != "" || l.request(two).Merged {
			t.Fatalf("it did not wait for a check that begins late: %q", on)
		}
		b, err := os.ReadFile(asked) // as if the wait were over
		if err != nil {
			t.Fatal(err)
		}
		b = since.ReplaceAll(b, []byte(`"at":"`+time.Now().Add(-11*time.Minute).UTC().Format(time.RFC3339)+`","commit":"`+l.request(one).Commit))
		if err := os.WriteFile(asked, b, 0o600); err != nil {
			t.Fatal(err)
		}
		l.watch(func() bool { return l.last(0, "autonomy.on") != "" })
		if on := l.last(0, "autonomy.on"); !strings.Contains(on, "pass again: "+l.full) {
			t.Error(on)
		}
		l.merges(two)
	})
	t.Run("only the repair of a broken main branch", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		planner := strings.ReplaceAll(mender, "REPO", l.full)
		if err := os.WriteFile(filepath.Join(l.dir, "planner.py"), []byte(planner), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd, _ := json.Marshal([]string{"sh", "-c", "if grep -q 'Repair the main branch' /work/job/ticket.json; then echo '# mended' >> a.py; exit; fi\n" + repair})
		old, _ := json.Marshal([]string{"sh", "-c", repair})
		config := strings.Replace(l.config, "autonomy: auto_now", "auto_mode: true", 1)
		config = strings.Replace(config, string(old), string(cmd), 1)
		l.save(config + "  plan: { on: true, provider: \"exec:python3 -I planner.py\" }\n  after_merge: { on: true, settle_minutes: 0 }\n")
		one, two := l.write(l.server, l.text("a.py", "")), l.write(l.server, l.text("b.py", ""))
		l.opened(one, two)
		l.until("the first merge", func() bool { return l.request(one).Merged || l.request(two).Merged })
		if l.request(two).Merged {
			one, two = two, one
		}
		l.ci(l.request(one).Commit, "failure")
		l.stays(two, "the CI of the main branch failed")

		os.Remove(filepath.Join(l.dir, "data", "asked.json")) // as if the last question were long ago
		var ticket struct{ URL string }
		var n int
		l.watch(func() bool {
			json.Unmarshal([]byte(l.last(0, "main.ticket")), &ticket)
			fmt.Sscan(ticket.URL[strings.LastIndex(ticket.URL, "/")+1:], &n)
			return n != 0 && l.last(n, "job.opened") != ""
		})
		mend := l.request(n)
		if mend.Merged || l.last(0, "autonomy.on") != "" {
			t.Fatalf("merged before its CI passed, or the lock is gone: %+v", mend)
		}
		l.ci(mend.Head.SHA, "success")
		l.merges(n)
		if l.request(two).Merged || l.last(0, "autonomy.on") != "" {
			t.Error("the lock ended with the merge of the repair")
		}
		l.ci(l.request(n).Commit, "failure") // the repair did not help, so a person has to look
		l.stays(two, "the CI of the main branch failed")
	})
	t.Run("a branch protection and a second account", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		if c := l.api(t, "POST", "/repos/"+l.full+"/branch_protections", map[string]any{"rule_name": "main", "required_approvals": 1}, nil); c != 201 {
			t.Fatal("protection:", c)
		}
		n := l.write(l.server, l.text("a.py", ""))
		l.opened(n)
		l.until("a merge that is refused", func() bool {
			return strings.Contains(l.last(n, "autonomy.held"), "rules") || l.last(n, "autonomy.merging") != ""
		})
		if l.request(n).Merged {
			t.Fatal("an admin token went around the protection")
		}
		second := l.account(true)
		l.secondToken = second.token
		l.save(strings.Replace(l.config, `token: "env:PROOFMILL_E2E_GITEA"`, `token: "env:PROOFMILL_E2E_GITEA", approver: "env:PROOFMILL_E2E_SECOND"`, 1))
		l.merges(n)
		if got := l.last(n, "autonomy.merging"); !strings.Contains(got, "the second account "+second.name+" approved this commit") {
			t.Error(got)
		}
	})
	t.Run("the switch is turned off", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		n := l.write(l.server, l.text("a.py", ""))
		l.opened(n)
		l.stays(n, "a check may still appear")
		l.save(strings.Replace(l.config, "autonomy: auto_now", "autonomy: propose", 1))
		began := time.Now()
		l.until("a time in which it would have merged", func() bool {
			if l.request(n).Merged {
				t.Fatal("merged after the switch was off")
			}
			return time.Since(began) > 75*time.Second
		})
		l.save(l.config)
		l.merges(n)
	})
	for name, c := range map[string]struct {
		author func(*line) *server
		extra  string
		label  func(l *line, n int) // after the label and before the job
		attack func(l *line, n int, p merge)
		want   string
	}{
		"a ticket from an outsider": {author: func(l *line) *server { return l.account(false) }, want: "may not write to"},
		"a text changed after the label": {label: func(l *line, n int) {
			at := fmt.Sprintf("/repos/%s/issues/%d", l.full, n)
			var before, now struct {
				Updated time.Time `json:"updated_at"`
			}
			l.api(l.t, "GET", at, nil, &before)
			wait(l.t, "an edit in a later second", func() bool {
				if c := l.api(l.t, "PATCH", at, map[string]string{"body": l.text("a.py", "And more.")}, &now); c != 201 {
					l.t.Fatal("change the text:", c)
				}
				return now.Updated.After(before.Updated)
			})
		}, want: "nobody can vouch for the text of the ticket"},
		"a text changed after the job": {attack: func(l *line, n int, _ merge) {
			if c := l.api(l.t, "PATCH", fmt.Sprintf("/repos/%s/issues/%d", l.full, n), map[string]string{"body": l.text("a.py", "And more.")}, nil); c != 201 {
				l.t.Fatal("change the text:", c) // an attack that never happened proves nothing
			}
		}, want: "was changed after the job had read it"},
		"a push after the review": {attack: func(l *line, _ int, p merge) {
			l.file(l.t, l.repo, "late.py", "print(1)\n", p.Head.Ref, "")
			var now merge
			l.api(l.t, "GET", fmt.Sprintf("/repos/%s/pulls/%d", l.full, p.Number), nil, &now)
			l.ci(now.Head.SHA, "success")
		}, want: "somebody pushed to the branch after the review"},
		"a request for changes": {attack: func(l *line, _ int, p merge) {
			who := l.account(true)
			if c := who.api(l.t, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", l.full, p.Number), map[string]string{"event": "REQUEST_CHANGES", "body": "no"}, nil); c != 200 {
				l.t.Fatal("review:", c)
			}
		}, want: "asked for changes"},
		"a check that fails later": {attack: func(l *line, _ int, p merge) { l.ci(p.Head.SHA, "failure") }, want: "the CI of the forge failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLine(t)
			author := l.server
			if c.author != nil {
				author = c.author(l)
			}
			n := l.write(author, l.text("a.py", c.extra))
			if c.label != nil {
				c.label(l, n)
			}
			l.opened(n)
			if c.attack != nil {
				c.attack(l, n, l.request(n))
			}
			l.stays(n, c.want)
		})
	}
	t.Run("a CI file in a change of code", func(t *testing.T) {
		t.Parallel()
		l := newLine(t)
		l.write(l.server, l.text("a.py", "WITHCI"))
		out := l.factory("run")
		var all []merge
		l.api(t, "GET", "/repos/"+l.full+"/pulls?state=all", nil, &all)
		if len(all) != 0 || !strings.Contains(out, "belongs to class ci_config") {
			t.Errorf("%+v: %s", all, out)
		}
	})
}
