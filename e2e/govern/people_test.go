package govern

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"golang.org/x/crypto/bcrypt"
)

const dexImage = "ghcr.io/dexidp/dex:v2.44.0"

// planner needs no model. Every call writes another plan, so a plan that is made twice shows.
const planner = `import json, os, sys
d = "plans"; os.makedirs(d, exist_ok=True)
q = json.load(sys.stdin)
if sys.argv[1] == "start":
    h = q["idempotency_key"]; f = os.path.join(d, h)
    if not os.path.exists(f):
        n = len(os.listdir(d)) + 1
        json.dump({"state": "succeeded", "plan": {"scope": "Plan %d" % n, "changes": [{"repo": q["input"]["repos"][0], "files": ["times.sh"]}],
          "risk_class": "network_exposure", "acceptance_checks": [{"name": "unit test", "command": "sh test.sh"}], "expected_result": "sh test.sh passes"},
          "usage": {"input_tokens": 1, "output_tokens": 1, "usd": 0.01, "measured": True}}, open(f, "w"))
    print(json.dumps({"output": {"handle": h}}))
else:
    print(json.dumps({"output": json.load(open(os.path.join(d, q["input"]["handle"])))}))
`

// dex starts a real identity provider with one password for all names.
func dex(t *testing.T, callback string, names ...string) (issuer, password string) {
	t.Helper()
	password = random()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost) // Dex refuses a lower cost than 10
	if err != nil {
		t.Fatal(err)
	}
	port, dir := freePort(t), t.TempDir()
	issuer = fmt.Sprintf("http://127.0.0.1:%d/dex", port)
	conf := fmt.Sprintf(`issuer: %s
storage: { type: memory }
web: { http: 0.0.0.0:5556 }
oauth2: { skipApprovalScreen: true }
enablePasswordDB: true
staticClients: [ { id: panel, public: true, name: panel, redirectURIs: [%q] } ]
staticPasswords:
`, issuer, callback)
	for _, n := range names {
		conf += fmt.Sprintf("  - { email: %s@example.com, username: %s, userID: id-%s, hash: '%s' }\n", n, n, n, hash)
	}
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(conf), 0o644)
	os.Chmod(dir, 0o755)
	name := "proofmill-govern-dex-" + random()
	docker(t, "run", "-d", "--pull", "missing", "--name", name, "--label", "proofmill.ws=govern", "-p", fmt.Sprintf("127.0.0.1:%d:5556", port),
		"-v", dir+":/etc/dex/cfg:ro", dexImage, "dex", "serve", "/etc/dex/cfg/config.yaml")
	t.Cleanup(func() {
		if t.Failed() {
			log, _ := exec.Command("docker", "logs", "--tail", "20", name).CombinedOutput()
			t.Logf("Dex: %s", log)
		}
		docker(t, "rm", "-f", "-v", name)
	})
	wait(t, "Dex answers", func() bool {
		resp, err := http.Get(issuer + "/.well-known/openid-configuration")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	return issuer, password
}

// A numbered ticket of a protected class, from the question to the merge, with a real login. The
// request must hold exactly the plan that the person saw.
func TestNumberedTicketWithRealLogin(t *testing.T) {
	t.Parallel()
	s := gitea(t)
	repo := s.newRepo(t)
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	home := "http://" + addr
	issuer, password := dex(t, home+"/callback", "otto", "paul", "zed")
	dir := s.newJob(t, repo, "docker", fix, "")
	file := filepath.Join(dir, "factory.yaml")
	b, _ := os.ReadFile(file)
	b = bytes.Replace(b, []byte("connection: tickets"), []byte("connection: forge"), 1)
	b = bytes.Replace(b, []byte("url: "), []byte("path: factory/"+repo+", url: "), 1)
	b = append(b, "  plan: { on: true, provider: \"exec:python3 -I planner.py\" }\n  gates: { on: true, policy: policy.yaml }\n"...)
	os.WriteFile(file, b, 0o600)
	os.WriteFile(filepath.Join(dir, "planner.py"), []byte(planner), 0o600)
	policy := func(version int, people string) {
		os.WriteFile(filepath.Join(dir, "policy.yaml"), fmt.Appendf(nil, `version: %d
login: { issuer: %q, client_id: panel }
plan_approval: [network_exposure]
people:
  - { id: otto@example.com, role: operator }
  - { id: factory }
%s`, version, issuer, people), 0o600)
	}
	policy(1, "  - { id: paul@example.com, role: approver }\n")
	var issue struct{ Number int }
	if c := s.api(t, "POST", "/repos/factory/"+repo+"/labels", map[string]string{"name": "factory", "color": "#336699"}, nil); c != 201 {
		t.Fatal("label:", c)
	}
	if c := s.api(t, "POST", "/repos/factory/"+repo+"/issues", map[string]string{"title": "times.sh gives a wrong result", "body": "3 times 4 should be 12"}, &issue); c != 201 {
		t.Fatal("issue:", c)
	}
	if c := s.api(t, "POST", fmt.Sprintf("/repos/factory/%s/issues/%d/labels", repo, issue.Number), map[string][]string{"labels": {"factory"}}, nil); c != 200 {
		t.Fatal("set the label:", c)
	}

	panel := s.command(t, dir, "panel", "--listen", addr)
	name := filepath.Join(dir, "panel.log")
	out, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	printed := func() string { b, _ := os.ReadFile(name); return string(b) }
	panel.Stdout, panel.Stderr = out, out
	if err := panel.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		panel.Process.Kill()
		panel.Wait()
		if t.Failed() {
			said := printed()
			t.Log(said[max(0, len(said)-3000):])
		}
	})
	wait(t, "the panel answers", func() bool {
		resp, err := http.Get(home + "/style.css")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return true
	})
	do := func(c *http.Client, method, address string, form url.Values) (int, string, *url.URL) {
		t.Helper()
		req, _ := http.NewRequest(method, address, strings.NewReader(form.Encode()))
		if method == "POST" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", home)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		page, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(page), resp.Request.URL
	}
	login := func(name, password string) (*http.Client, int) {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		_, _, form := do(c, "GET", home, nil)
		code, _, _ := do(c, "POST", form.String(), url.Values{"login": {name + "@example.com"}, "password": {password}})
		return c, code
	}
	if _, code := login("otto", "wrong"); code != 401 {
		t.Error("a wrong password:", code)
	}
	if _, code := login("zed", password); code != 403 {
		t.Error("somebody without a role:", code)
	}
	otto, code := login("otto", password)
	if code != 200 {
		t.Fatal("control: an operator cannot log in:", code)
	}
	paul, _ := login("paul", password)

	// start presses the button until a run ends with another record of this kind.
	start := func(action string) {
		t.Helper()
		before := count(t, dir, action)
		wait(t, action, func() bool {
			do(otto, "POST", home+"/start", nil)
			return count(t, dir, action) > before
		})
	}
	start("job.waiting")
	// The same answer again is no new record, so the output of the panel shows that two more runs ended.
	waits := func() int { return strings.Count(printed(), `"state":"waiting"`) }
	before := waits()
	wait(t, "two more runs", func() bool {
		do(otto, "POST", home+"/start", nil)
		return waits() >= before+2
	})
	if n := count(t, dir, "plan"); n != 1 {
		t.Error("plans for one question:", n)
	}
	_, page, _ := do(paul, "GET", home+"/approvals", nil)
	hash := regexp.MustCompile(`name="hash" value="([0-9a-f]{64})"`).FindStringSubmatch(page)
	if hash == nil || !strings.Contains(page, "Plan 1") {
		t.Fatalf("no plan to approve: %s", page)
	}
	answer := url.Values{"hash": {hash[1]}, "answer": {"approve"}}
	if code, _, _ := do(paul, "POST", home+"/approvals", answer); code != 200 {
		t.Fatal("control: an approver cannot approve:", code)
	}
	if code, _, _ := do(paul, "POST", home+"/approvals", url.Values{"hash": {hash[1]}, "answer": {"reject"}}); code != 409 {
		t.Error("a second answer:", code)
	}
	start("job.opened")
	p := s.pulls(t, repo)
	if len(p) != 1 || !strings.Contains(p[0].Body, "Plan 1") {
		t.Fatalf("the request does not hold the approved plan: %+v", p)
	}
	if plans, _ := os.ReadDir(filepath.Join(dir, "plans")); len(plans) != 1 {
		t.Error("the planner was asked again:", len(plans))
	}
	recs, _ := audit.Read(audit.File(filepath.Join(dir, "data")))
	if !slices.ContainsFunc(recs, func(r audit.Record) bool {
		return r.Action == "gate.plan" && strings.Contains(string(r.Detail), "approved by paul@example.com")
	}) {
		t.Error("the log does not name the person who approved")
	}

	policy(2, "")
	if code, _, _ := do(paul, "GET", home+"/", nil); code != 403 {
		t.Error("a removed person still reads:", code)
	}
	if code, _, _ := do(otto, "GET", home+"/", nil); code != 200 {
		t.Error("control: the others go on:", code)
	}
	do(otto, "POST", home+"/logout", nil)
	if _, _, at := do(otto, "GET", home+"/", nil); !strings.HasPrefix(at.String(), issuer) {
		t.Error("after the logout the panel still answers at", at)
	}
}
