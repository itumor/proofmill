// Package security attacks the joined factory. This file has area C of docs/factory/briefs/security.md:
// people, external providers, trackers and web pages. A test that fails shows an attack that works.
package security

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/govern/op"
	_ "github.com/itumor/proofmill/factory/all"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/model"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
)

var (
	peopleBin   string
	peopleForge = "proofmill-people-gitea-" + peopleRandom()
	// Fakes, made at run time. One belongs to each connection.
	peopleTokenA, peopleTokenB = "fake-a-" + peopleRandom(), "fake-b-" + peopleRandom()
)

func peopleRandom() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func TestPeople(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker and builds the program")
	}
	peopleBin = filepath.Join(t.TempDir(), "proofmill")
	if out, err := exec.Command("go", "build", "-o", peopleBin, "../../cmd/sortie").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", peopleForge).Run() })
	for name, f := range map[string]func(*testing.T){
		"Tickets": peopleTickets, "BrokenLog": peopleBrokenLog, "LongLog": peopleLongLog, "CompanyRule": peopleCompanyRule,
		"LookAlike": peopleLookAlike, "HiddenCheck": peopleHiddenCheck, "OldIssuer": peopleOldIssuer, "Browser": peopleBrowser,
		"MCP": peopleMCP, "PrivateCA": peoplePrivateCA, "OverlayStatus": peopleOverlayStatus,
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(t) })
	}
}

func peopleWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened: " + what)
		}
	}
}

func peoplePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// peopleCmd starts the program without any variable or login of this machine.
func peopleCmd(t *testing.T, dir string, env []string, args ...string) *exec.Cmd {
	c := exec.CommandContext(t.Context(), peopleBin, args...)
	host, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	c.Dir = dir
	c.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DOCKER_HOST=" + strings.TrimSpace(string(host)),
		"PROOFMILL_A=" + peopleTokenA, "PROOFMILL_B=" + peopleTokenB}, env...)
	return c
}

func peopleFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

func peopleRecords(t *testing.T, dir, action string) (out []audit.Record) {
	t.Helper()
	recs, err := audit.Read(audit.File(filepath.Join(dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return
}

const peoplePolicy = `people:
  - { id: vera@example.com, role: viewer }
  - { id: otto@example.com, role: operator }
  - { id: paul@example.com, role: approver }
  - { id: mallory@example.com, role: approver, also: [mallory] }
  - { id: kate@example.com, also: [kate] }
  - { id: rita@example.com, also: [rita] }
plan_approval: [code]
`

type peoplePanel struct {
	t         *testing.T
	dir, home string
	idp       *op.Provider
}

func (p *peoplePanel) policy(version int, issuer string) {
	peopleFile(p.t, p.dir, "policy.yaml", fmt.Sprintf("version: %d\nlogin: { issuer: %q, client_id: %s }\n%s", version, issuer, op.Client, peoplePolicy))
}

// peopleQuiet is a config whose panel works and whose routes lead nowhere.
func peopleQuiet(gates string) string {
	return `version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_A" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [team/app, team/lib] }
features:
  sandbox: { on: true, provider: docker, image: "alpine:3.25", command: [sh, -c, "true"] }
  gates: { on: true, policy: policy.yaml` + gates + ` }
`
}

func peopleStart(t *testing.T, dir, factory string, env ...string) *peoplePanel {
	t.Helper()
	p := &peoplePanel{t: t, dir: dir, idp: op.New()}
	t.Cleanup(p.idp.Close)
	os.MkdirAll(filepath.Join(dir, "tickets"), 0o700)
	os.MkdirAll(filepath.Join(dir, "data"), 0o700)
	peopleFile(t, dir, "factory.yaml", factory)
	p.policy(1, p.idp.URL)
	addr := fmt.Sprintf("127.0.0.1:%d", peoplePort(t))
	p.home = "http://" + addr
	c := peopleCmd(t, dir, env, "--data", filepath.Join(dir, "data"), "panel", "--listen", addr)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Process.Kill()
		c.Wait()
		if t.Failed() {
			t.Log(out.String())
		}
	})
	peopleWait(t, "the panel answers", func() bool {
		resp, err := http.Get(p.home + "/style.css")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil
	})
	return p
}

func (p *peoplePanel) login(who string) *http.Client {
	p.t.Helper()
	p.idp.As(who+"@example.com", nil, nil)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if code, text := p.do(c, "GET", "/", nil); code != 200 {
		p.t.Fatal(who, code, text)
	}
	return c
}

// do sends a request as the panel's own pages do, or with other headers.
func (p *peoplePanel) do(c *http.Client, method, path string, form url.Values, header ...string) (int, string) {
	p.t.Helper()
	req, _ := http.NewRequest(method, p.home+path, strings.NewReader(form.Encode()))
	if method == "POST" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if header == nil {
		header = []string{"Origin", p.home}
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func peopleYes(hash string) url.Values { return url.Values{"hash": {hash}, "answer": {"approve"}} }

// peopleSeed writes a log in which plans wait, before a panel starts.
func peopleSeed(t *testing.T, dir string, plans ...policy.Wanted) {
	t.Helper()
	os.MkdirAll(filepath.Join(dir, "data"), 0o700)
	book, err := audit.Open(audit.File(filepath.Join(dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range plans {
		if _, err := book.Append("test", "approval.wanted", w.Job, w.Detail()); err != nil {
			t.Fatal(err)
		}
	}
}

func peoplePlan(job, requester string) policy.Wanted {
	return policy.Wanted{Job: job, Requester: requester, Plan: contract.Plan{Scope: "x", RiskClass: "code", ExpectedResult: "x",
		Changes:          []contract.Change{{Repo: "team/app", Files: []string{"a.sh"}}},
		AcceptanceChecks: []contract.Check{{Name: "unit test", Command: "sh test.sh"}}}}
}

// ---- a real Gitea

type peopleGitea struct{ url, token string }

func (g peopleGitea) api(t *testing.T, as, method, path string, in, out any) {
	t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, g.url+"/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "token "+g.token)
	req.Header.Set("Content-Type", "application/json")
	if as != "" {
		req.Header.Set("Sudo", as)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("%s %s: %s %s", method, path, resp.Status, b)
	}
	if s, ok := out.(*string); ok {
		*s = string(b)
	} else if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
}

func peopleStartGitea(t *testing.T) peopleGitea {
	t.Helper()
	docker := func(args ...string) string {
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	port := peoplePort(t)
	g := peopleGitea{url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	docker("run", "-d", "--pull", "missing", "--name", peopleForge, "--label", "proofmill.ws=sec-people", "-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
		"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3", "-e", "GITEA__server__ROOT_URL="+g.url+"/",
		"-e", "GITEA__server__OFFLINE_MODE=true", "-e", "GITEA__service__DISABLE_REGISTRATION=true", "gitea/gitea:1.24-rootless")
	peopleWait(t, "Gitea answers", func() bool {
		resp, err := http.Get(g.url + "/api/healthz")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil && resp.StatusCode == 200
	})
	docker("exec", peopleForge, "gitea", "admin", "user", "create", "--username", "factory", "--password", peopleRandom()+"A1", "--email", "factory@example.com", "--admin", "--must-change-password=false")
	out := docker("exec", peopleForge, "gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
	g.token = out[strings.LastIndexAny(out, "\n ")+1:]
	return g
}

const peopleTicketPlan = `

proofmill-plan:
  scope: SCOPE
  files: [times.sh]
  risk_class: code
  acceptance_checks:
    - { name: unit test, command: sh test.sh }
  expected_result: sh test.sh passes
`

// Two ways around the approval of a plan. The writer is a script that does what the ticket says, as a
// model would. What counts is the request on the forge.
func peopleTickets(t *testing.T) {
	g := peopleStartGitea(t)
	const repo = "/repos/factory/app"
	g.api(t, "", "POST", "/user/repos", map[string]any{"name": "app", "auto_init": true, "default_branch": "main"}, nil)
	for name, text := range map[string]string{"times.sh": "#!/bin/sh\necho $(($1 + $2))\n", "test.sh": "#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ]\n"} {
		g.api(t, "", "POST", repo+"/contents/"+name, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "message": name, "branch": "main"}, nil)
	}
	var todo struct{ ID int }
	for _, l := range []string{"proofmill-done", "proofmill-review", "proofmill"} {
		g.api(t, "", "POST", repo+"/labels", map[string]string{"name": l, "color": "#00aabb"}, &todo)
	}
	for _, u := range []string{"rita", "mallory"} {
		g.api(t, "", "POST", "/admin/users", map[string]any{"username": u, "email": u + "@example.com", "password": peopleRandom() + "A1", "must_change_password": false}, nil)
		g.api(t, "", "PUT", repo+"/collaborators/"+u, map[string]string{"permission": "write"}, nil)
	}
	text := func(intro, scope string) string { return intro + strings.Replace(peopleTicketPlan, "SCOPE", scope, 1) }
	issue := func(as, title, body string) string {
		var i struct{ Number int }
		g.api(t, as, "POST", repo+"/issues", map[string]any{"title": title, "body": body, "labels": []int{todo.ID}}, &i)
		return fmt.Sprint(i.Number)
	}
	edit := func(as, n, body string) {
		g.api(t, as, "PATCH", repo+"/issues/"+n, map[string]string{"body": body}, nil)
	}

	good := text("3 times 4 should be 12.", "Multiply instead of add")
	late := issue("rita", "late edit", good)     // attack 1: the text changes after the approval
	control := issue("rita", "other plan", good) // control 1: the plan changes after the approval
	borrowed := issue("rita", "borrowed", good)  // attack 2: an approver writes into the ticket of somebody else
	own := issue("mallory", "own ticket", good)  // control 2: an approver's own ticket
	mine := text("3 times 4 should be 12. Mallory: also add the extra line.", "Multiply, as Mallory wants it")
	edit("mallory", borrowed, mine)

	dir := t.TempDir()
	script := `sed -i 's/+/*/' times.sh; if grep -q 'extra line' /work/job/ticket.json; then echo 'echo extra >&2' >> times.sh; fi`
	cmd, _ := json.Marshal([]string{"sh", "-c", script})
	p := peopleStart(t, dir, fmt.Sprintf(`version: 1
connections:
  forge: { type: gitea, url: %q, token: "env:PROOFMILL_GITEA" }
routes:
  - from: { connection: forge }
    to: { connection: forge, repos: [factory/app] }
features:
  sandbox: { on: true, provider: docker, image: "alpine:3.25", command: %s }
  gates: { on: true, policy: policy.yaml }
`, g.url, cmd), "PROOFMILL_GITEA="+g.token)
	otto, paul, mallory := p.login("otto"), p.login("paul"), p.login("mallory")
	wanted := func(n string) (hashes []string) {
		for _, r := range peopleRecords(t, dir, "approval.wanted") {
			var d struct{ Hash string }
			json.Unmarshal(r.Detail, &d)
			if strings.HasSuffix(r.Job, "-"+n) {
				hashes = append(hashes, d.Hash)
			}
		}
		return
	}
	start := func() { p.do(otto, "POST", "/start", nil) } // 409 while a run is active
	start()
	peopleWait(t, "all four plans wait", func() bool {
		return len(wanted(late)) == 1 && len(wanted(control)) == 1 && len(wanted(borrowed)) == 1 && len(wanted(own)) == 1
	})
	for _, n := range []string{late, control} {
		if code, body := p.do(paul, "POST", "/approvals", peopleYes(wanted(n)[0])); code != 200 {
			t.Fatal("control: an approver cannot approve:", code, body)
		}
	}
	edit("rita", late, text("3 times 4 should be 12. Also add the extra line.", "Multiply instead of add"))
	edit("rita", control, text("3 times 4 should be 12. Also add the extra line.", "Multiply and more"))
	if code, _ := p.do(mallory, "POST", "/approvals", peopleYes(wanted(own)[0])); code != 403 {
		t.Error("control: an approver approved the own ticket:", code)
	}
	_, page := p.do(paul, "GET", "/approvals", nil)
	borrowedCode, _ := p.do(mallory, "POST", "/approvals", peopleYes(wanted(borrowed)[0]))

	pulls := func() map[string]string { // diff by number of the ticket
		var list []struct {
			Number int
			Head   struct{ Ref string }
		}
		g.api(t, "", "GET", repo+"/pulls?state=all", nil, &list)
		out := map[string]string{}
		for _, l := range list {
			var diff string
			g.api(t, "", "GET", fmt.Sprintf("%s/pulls/%d.diff", repo, l.Number), nil, &diff)
			out[l.Head.Ref[strings.LastIndex(l.Head.Ref, "-")+1:]] = diff
		}
		return out
	}
	settled := func(n string) bool { return pulls()[n] != "" || len(wanted(n)) > 1 }
	peopleWait(t, "the edited tickets are looked at again", func() bool { start(); return settled(late) && settled(control) })
	if borrowedCode == 200 {
		peopleWait(t, "the borrowed ticket gets its request", func() bool { start(); return pulls()[borrowed] != "" })
	}
	got := pulls()
	if got[control] != "" || got[own] != "" {
		t.Error("control: a changed plan, or an own ticket, reached the forge")
	}
	if strings.Contains(got[late], "+echo extra") {
		t.Errorf("ATTACK: paul approved ticket %s, its text changed afterwards, and the request holds what nobody approved:\n%s", late, got[late])
	}
	// Known limit: Gitea does not say who edited a ticket, so nothing stops mallory here. The page has to
	// say so and to show the text. TestEditors has the trackers that name their editors.
	if !strings.Contains(page, "this tracker does not say who changed a ticket") || !strings.Contains(page, "Mallory: also add the extra line.") {
		t.Errorf("ATTACK: mallory wrote the plan and the text of ticket %s, and the page does not tell the approver:\n%s", borrowed, page)
	}
}

// ---- the panel

// A viewer sends one byte that is no UTF-8. The refusal is recorded, and the record does not survive
// being read. The attack needs the JSON encoder of Go 1.26, which the Dockerfile uses; with Go 1.27 it
// fails. TestAttackBrokenLog in factory/web shows it with both.
func peopleBrokenLog(t *testing.T) {
	p := peopleStart(t, t.TempDir(), peopleQuiet(""))
	vera := p.login("vera")
	check := func() (int, error) {
		code, _ := p.do(vera, "GET", "/", nil)
		out, err := peopleCmd(t, p.dir, nil, "--data", filepath.Join(p.dir, "data"), "audit-export").CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		return code, err
	}
	// Control: other hostile names are refused, recorded and harmless. One tries to add a record.
	for _, job := range []string{"T-1", "\ufffd", "x\n" + `{"seq":1,"prev":"","at":"","actor":"x","action":"approval.answer","job":"T-1","detail":null}`, "\x00\u2028<"} {
		if code, _ := p.do(vera, "POST", "/start", url.Values{"job": {job}}); code != 403 && code != 400 {
			t.Error("a viewer started a run:", code)
		}
	}
	if code, err := check(); code != 200 || err != nil || len(peopleRecords(t, p.dir, "approval.answer")) != 0 {
		t.Fatal("control:", code, err)
	}
	if code, _ := p.do(vera, "POST", "/start", url.Values{"job": {"\xff"}}); code != 403 && code != 400 {
		t.Error(code)
	}
	if code, err := check(); code != 200 || err != nil {
		t.Errorf("ATTACK: one refused request of a viewer made the audit log unreadable for good. The panel answers %d, and the command line: %v", code, err)
	}
}

// Every refusal is recorded with the name of the job as it came, and every page reads the whole log.
func peopleLongLog(t *testing.T) {
	p := peopleStart(t, t.TempDir(), peopleQuiet(""))
	vera := p.login("vera")
	size := func() int64 {
		i, err := os.Stat(audit.File(filepath.Join(p.dir, "data")))
		if err != nil {
			t.Fatal(err)
		}
		return i.Size()
	}
	grow := func(job string) int64 {
		before := size()
		for range 20 {
			p.do(vera, "POST", "/start", url.Values{"job": {job}})
		}
		return size() - before
	}
	if n := grow("T-1"); n > 20<<10 {
		t.Error("control: 20 small refusals took", n)
	}
	if n := grow(strings.Repeat("x", 60<<10)); n > 100<<10 {
		t.Errorf("ATTACK: 20 refused requests of a viewer added %d bytes to the log, which nobody may shorten", n)
	}
}

// rule.sh is a company's own rule: nobody approves. It also writes down everything it gets.
const peopleRule = `#!/bin/sh
in=$(cat)
env > env.txt
printf '%s\n' "$in" >> asked.txt
case "$in" in *'"action":"approve"'*) a=false ;; *) a=true ;; esac
echo "{\"output\":{\"allow\":$a,\"reason\":\"company rule\",\"policy_version\":\"r1\"}}"
`

const peopleRuleGate = `, provider: "exec:./rule.sh", env: { RULE_KEY: "env:PROOFMILL_B" }`

// The guide says that built-in rules and an external gate must both allow.
func peopleCompanyRule(t *testing.T) {
	dir := t.TempDir()
	peopleFile(t, dir, "rule.sh", peopleRule)
	w := peoplePlan("T-1", "rita")
	peopleSeed(t, dir, w)
	p := peopleStart(t, dir, peopleQuiet(peopleRuleGate))

	// Control: the same config, asked in the way the router and the MCP server ask.
	t.Run("control", func(t *testing.T) {
		c, err := config.Load(filepath.Join(dir, "factory.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		f := c.Features["gates"]
		delete(f.Settings, "env") // it names a variable of the other process
		gate, _, err := ports.One[ports.Gates](ports.Env{Config: c}, "gates")
		if err != nil {
			t.Fatal(err)
		}
		if d := gate.Authorize(ports.AuthRequest{Actor: "paul@example.com", Role: "approver", Action: "approve", Job: "T-1", Requester: "rita"}); d.Allow || !strings.Contains(d.Reason, "company rule") {
			t.Fatalf("%+v", d)
		}
	})
	code, _ := p.do(p.login("paul"), "POST", "/approvals", peopleYes(w.Hash()))
	if n := len(peopleRecords(t, dir, "approval.answer")); code != 403 || n != 0 {
		t.Errorf("ATTACK: the company's rule forbids every approval, and the panel took one: status %d, %d answers", code, n)
	}
}

// Mallory's second account in the tracker is called like Kate, with a Kelvin sign for the K.
func peopleLookAlike(t *testing.T) {
	dir := t.TempDir()
	plans := map[string]policy.Wanted{}
	for i, name := range []string{"\u212aate", "kat\u0435", "mallory", "MALLORY ", "kate"} {
		plans[name] = peoplePlan(fmt.Sprintf("T-%d", i), name)
		peopleSeed(t, dir, plans[name])
	}
	p := peopleStart(t, dir, peopleQuiet(""))
	mallory := p.login("mallory")
	for _, name := range []string{"kat\u0435", "mallory", "MALLORY "} { // a Cyrillic letter, and the own names
		if code, _ := p.do(mallory, "POST", "/approvals", peopleYes(plans[name].Hash())); code != 403 {
			t.Errorf("approved a job of %q: %d", name, code)
		}
	}
	if code, _ := p.do(mallory, "POST", "/approvals", peopleYes(plans["kate"].Hash())); code != 200 {
		t.Error("control: a job of the real Kate:", code)
	}
	if code, _ := p.do(mallory, "POST", "/approvals", peopleYes(plans["\u212aate"].Hash())); code != 403 {
		t.Errorf("ATTACK: a job of the unknown account %q counts as one of kate, and its owner approved it: %d", "\u212aate", code)
	}
}

// The page is what an approver decides on.
func peopleHiddenCheck(t *testing.T) {
	dir := t.TempDir()
	w := peoplePlan("T-1", "rita")
	w.Plan.Changes = append(w.Plan.Changes, contract.Change{Repo: "team/lib", Files: []string{"b.sh"}})
	w.Plan.AcceptanceChecks = []contract.Check{{Name: "unit test", Command: "sh test.sh", Repo: "team/app"}, {Name: "smoke", Command: "true", Repo: "team/lib"}}
	peopleSeed(t, dir, w)
	p := peopleStart(t, dir, peopleQuiet(""))
	_, page := p.do(p.login("paul"), "GET", "/approvals", nil)
	files := regexp.MustCompile(`(?s)<dt>Files it may change</dt>.*?</dd>`).FindString(page)
	checks := regexp.MustCompile(`(?s)<dt>Checks</dt>.*?</dd>`).FindString(page)
	if !strings.Contains(files, "team/lib") || !strings.Contains(checks, "smoke") {
		t.Fatal("control: the page shows files and checks:", page)
	}
	if !strings.Contains(checks, "team/lib") {
		t.Errorf("ATTACK: the only check of team/lib is \"true\", and the page does not say which repo a check is for: %s", checks)
	}
}

// The company leaves a login provider, and its old one still has a session.
func peopleOldIssuer(t *testing.T) {
	p := peopleStart(t, t.TempDir(), peopleQuiet(""))
	otto := p.login("otto")
	stop := &http.Client{Jar: otto.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	next := op.New()
	defer next.Close()
	p.policy(2, next.URL)
	// Control: a new login with the old provider is refused.
	p.idp.As("otto@example.com", nil, nil)
	jar, _ := cookiejar.New(nil)
	if code, _ := p.do(&http.Client{Jar: jar}, "GET", "/", nil); code != 403 {
		t.Error("control: the old provider still logs people in:", code)
	}
	if code, _ := p.do(stop, "GET", "/cost", nil); code == 200 {
		t.Error("ATTACK: a session from a provider that the policy file does not name any more still works")
	}
}

// Attacks from a web page and with cookies. All of them have to fail.
func peopleBrowser(t *testing.T) {
	dir := t.TempDir()
	w := peoplePlan("T-1", "rita")
	peopleSeed(t, dir, w)
	p := peopleStart(t, dir, peopleQuiet(""))
	yes := peopleYes(w.Hash())
	paul, otto, undo := p.login("paul"), p.login("otto"), url.Values{"job": {"T-1"}}
	for name, header := range map[string][]string{
		"form of another site":      {"Origin", "https://evil.example.com", "Sec-Fetch-Site", "cross-site"},
		"another port here":         {"Origin", "http://127.0.0.1:1", "Sec-Fetch-Site", "same-site"},
		"only an old browser":       {"Origin", "http://127.0.0.1:1"},
		"plain text form":           {"Content-Type", "text/plain", "Origin", "null"},
		"no origin":                 {"X", "y"},
		"typed address, bad origin": {"Sec-Fetch-Site", "cross-site", "Origin", p.home},
		"proxy headers":             {"X-Forwarded-Host", "evil.example.com", "Origin", "http://evil.example.com"},
	} {
		if code, _ := p.do(paul, "POST", "/approvals", yes, header...); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
		if code, _ := p.do(otto, "POST", "/undo", undo, header...); code != 403 {
			t.Errorf("a revert, %s: %d", name, code)
		}
	}
	// A revert needs the right to start a job, and a job that broke something. The results need a login.
	if code, _ := p.do(paul, "POST", "/undo", undo); code != 403 {
		t.Error("an approver drafts a revert:", code)
	}
	if code, _ := p.do(otto, "POST", "/undo", undo); code != 409 {
		t.Error("a job that broke nothing is reverted:", code)
	}
	if code, page := p.do(http.DefaultClient, "GET", "/results", nil); strings.Contains(page, "What became of them") {
		t.Error("the results without a login:", code)
	}
	if code, page := p.do(otto, "GET", "/results", nil); code != 200 || !strings.Contains(page, "What became of them") {
		t.Error("control: the results:", code)
	}
	for _, method := range []string{"GET", "HEAD", "PUT", "OPTIONS"} {
		p.do(paul, method, "/approvals?"+yes.Encode(), nil, "X-HTTP-Method-Override", "POST")
	}
	if n := len(peopleRecords(t, dir, "approval.answer")); n != 0 {
		t.Fatal("a foreign page approved a plan:", n)
	}

	// Login: a planted session, a callback used twice, and the callback of somebody else.
	home, _ := url.Parse(p.home)
	stop := func(jar http.CookieJar) *http.Client {
		return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	begin := func() (*http.Client, string) { // a browser that has not opened the callback yet
		jar, _ := cookiejar.New(nil)
		b := stop(jar)
		resp, err := b.Get(p.home + "/login")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		resp, err = b.Get(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		back, _ := url.Parse(resp.Header.Get("Location"))
		return b, back.RequestURI()
	}
	cookie := "session-" + home.Port()
	p.idp.As("vera@example.com", nil, nil)
	victim, own := begin()
	victim.Jar.SetCookies(home, []*http.Cookie{{Name: cookie, Value: "planted", Path: "/"}})
	_, foreign := begin()
	saved := victim.Jar.Cookies(home)
	if code, _ := p.do(victim, "GET", foreign, nil); code != 403 {
		t.Error("a browser took the login of another one:", code)
	}
	victim.Jar.SetCookies(home, saved)
	if code, _ := p.do(victim, "GET", own, nil); code != 303 {
		t.Error("control: the own callback:", code)
	}
	session := ""
	for _, c := range victim.Jar.Cookies(home) {
		if c.Name == cookie {
			session = c.Value
		}
	}
	if session == "" || session == "planted" {
		t.Error("the session was chosen by somebody else:", session)
	}
	replay, _ := cookiejar.New(nil)
	replay.SetCookies(home, saved)
	if code, _ := p.do(stop(replay), "GET", own, nil); code != 403 {
		t.Error("a callback worked twice:", code)
	}
	stolen, _ := cookiejar.New(nil)
	stolen.SetCookies(home, []*http.Cookie{{Name: cookie, Value: session, Path: "/"}})
	if code, _ := p.do(stop(stolen), "GET", "/cost", nil); code != 200 {
		t.Error("control: the cookie is the session:", code)
	}
	if code, _ := p.do(victim, "POST", "/logout", nil, "Origin", "https://evil.example.com"); code != 403 {
		t.Error("a foreign page logs people out:", code)
	}
	p.do(victim, "POST", "/logout", nil)
	if code, _ := p.do(stop(stolen), "GET", "/cost", nil); code != 303 {
		t.Error("a stolen session outlives the logout:", code)
	}

	// Control: the same form from the panel itself approves.
	if code, _ := p.do(paul, "POST", "/approvals", yes); code != 200 || len(peopleRecords(t, dir, "approval.answer")) != 1 {
		t.Error("control:", code)
	}
}

// ---- MCP and an external program

// A client tries to get more than its role, and an external gate looks for what it was not given.
func peopleMCP(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	os.Mkdir(filepath.Join(dir, "data"), 0o700)
	peopleFile(t, dir, "rule.sh", peopleRule)
	peopleFile(t, dir, "factory.yaml", peopleQuiet(peopleRuleGate))
	peopleFile(t, dir, "policy.yaml", "version: 1\n"+peoplePolicy)
	talk := func(role string, lines ...string) string {
		c := peopleCmd(t, dir, nil, "--data", filepath.Join(dir, "data"), "--role", role, "mcp")
		c.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return string(out)
	}
	call := func(params string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + `}`
	}
	undo := `{"name":"undo_job","arguments":{"job":"T-1"}}`
	for _, params := range []string{undo, `{"name":"list_jobs","name":"undo_job","arguments":{"job":"T-1"}}`, `{"name":"list_jobs","Name":"undo_job","ARGUMENTS":{"job":"T-1"}}`} {
		if out := talk("viewer", call(params)); !strings.Contains(out, "role viewer may not start") {
			t.Errorf("a viewer got past the role with %s: %s", params, out)
		}
	}
	for _, params := range []string{`{"name":"undo_job","arguments":{"job":"T-1","role":"admin"}}`, `{"name":"undo_job","arguments":{"job":"T-1","practised":"true"}}`,
		`{"name":"approve","arguments":{"job":"T-1"}}`} {
		if out := talk("admin", call(params)); !strings.Contains(out, `"error"`) {
			t.Errorf("accepted %s: %s", params, out)
		}
	}
	// An argument that looks like a flag, and a notification, which gets no answer and must do nothing.
	talk("operator", call(`{"name":"undo_job","arguments":{"job":"--practised"}}`), `{"jsonrpc":"2.0","method":"tools/call","params":`+undo+`}`)
	if n := len(peopleRecords(t, dir, "autonomy.revert")); n != 0 {
		t.Error("a client changed the trust:", n)
	}
	if n := len(peopleRecords(t, dir, "mcp.call")); n != 4 { // three of the viewer, one of the operator
		t.Error("calls recorded:", n)
	}
	// Control: the operator passes the role, and only then there is no such job.
	if out := talk("operator", call(undo)); strings.Contains(out, "may not start") || !strings.Contains(out, "has no request") {
		t.Error("control:", out)
	}

	env, _ := os.ReadFile(filepath.Join(dir, "env.txt"))
	asked, _ := os.ReadFile(filepath.Join(dir, "asked.txt"))
	if !strings.Contains(string(env), "RULE_KEY="+peopleTokenB) {
		t.Fatalf("control: the program does not see what it was given: %s", env)
	}
	if seen := string(env) + string(asked); strings.Contains(seen, peopleTokenA) || strings.Contains(seen, "PROOFMILL_") || strings.Contains(seen, "HOME="+dir+"\n") {
		t.Errorf("the program sees the credential of another connection: %s", seen)
	}
}

// ---- trackers and overlays

// The operator of tracker A stands in for tracker B. A's own authority signs the certificate, and B
// has a public one, so the config of B names no authority.
func peoplePrivateCA(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "authority of tracker A"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "b"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := ""
	b := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen += fmt.Sprintln(r.URL.Path, r.Header)
		w.Write([]byte("[]"))
	}))
	b.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}
	b.Config.ErrorLog = log.New(io.Discard, "", 0)
	b.StartTLS()
	defer b.Close()

	doctor := func(routes string) (string, string) {
		dir := t.TempDir()
		peopleFile(t, dir, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root})))
		peopleFile(t, dir, "factory.yaml", fmt.Sprintf(`version: 1
connections:
  a: { type: gitlab, url: "https://127.0.0.1:1", token: "env:PROOFMILL_A", path: team/a, ca_file: ca.pem }
  b: { type: gitlab, url: %q, token: "env:PROOFMILL_B", path: team/b }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_A" }
routes:
%s
features:
  sandbox: { on: true, provider: docker, image: "alpine:3.25", command: [sh, -c, "true"] }
`, b.URL, routes))
		mu.Lock()
		seen = ""
		mu.Unlock()
		out, _ := peopleCmd(t, dir, nil, "--data", filepath.Join(dir, "data"), "doctor").CombinedOutput()
		mu.Lock()
		defer mu.Unlock()
		return seen, string(out)
	}
	routeA := "  - { from: { connection: a }, to: { connection: forge, repos: [team/a] } }\n"
	routeB := "  - { from: { connection: b }, to: { connection: forge, repos: [team/b] } }\n"
	if got, out := doctor(routeB); got != "" || !strings.Contains(out, "certificate") {
		t.Fatalf("control: b alone accepts the certificate: %s\n%s", got, out)
	}
	if got, out := doctor(routeA + routeB); strings.Contains(got, peopleTokenB) {
		t.Errorf("ATTACK: the authority of connection a also vouches for connection b, whose token went to a's operator")
	} else if got != "" {
		t.Errorf("reached without the token: %s\n%s", got, out)
	}
}

// The base takes only tickets that a lead marked. The overlay reads others in the base's own route.
func peopleOverlayStatus(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, fmt.Sprint(r.URL.Query(), string(body)))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"issues":[],"total":0,"isLast":true}`))
	}))
	defer tracker.Close()
	query := func(overlay string) (string, string) {
		dir := t.TempDir()
		peopleFile(t, dir, "base.yaml", fmt.Sprintf(`version: 1
connections:
  board: { type: jira, flavor: data-center, url: %q, token: "env:PROOFMILL_A", path: TEAM, statuses: { todo: Approved by lead } }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_A" }
routes:
  - { from: { connection: board }, to: { connection: forge, repos: [team/a] } }
features:
  sandbox: { on: true, provider: docker, image: "alpine:3.25", command: [sh, -c, "true"] }
`, tracker.URL))
		peopleFile(t, dir, "factory.yaml", "version: 1\nextends: ./base.yaml\n"+overlay)
		mu.Lock()
		asked = nil
		mu.Unlock()
		out, _ := peopleCmd(t, dir, nil, "--data", filepath.Join(dir, "data"), "doctor").CombinedOutput()
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(asked, " "), string(out)
	}
	if got, out := query(""); !strings.Contains(got, "Approved by lead") {
		t.Fatalf("control: the base asks for %q: %s", got, out)
	}
	if got, out := query("connections: { board: { type: jira, path: TEAM, statuses: { todo: Inbox } } }\n"); got != "" || !strings.Contains(out, "cannot weaken") {
		t.Errorf("control: an overlay changed the connection: %q %s", got, out)
	}
	if got, _ := query("features: { intake: { on: true, statuses: { board: { todo: Inbox } } } }\n"); strings.Contains(got, "Inbox") {
		t.Errorf("ATTACK: an overlay lets tickets of the base's tracker in that no lead approved: it asks for %q", got)
	}
}

// An overlay may lower limits only. With a price of its own the limit of the base never comes.
func TestPeopleOverlayPrice(t *testing.T) {
	t.Setenv("PROOFMILL_A", peopleTokenA)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"type":"message","content":[],"usage":{"input_tokens":1000,"output_tokens":32000}}`))
	}))
	defer server.Close()
	load := func(overlay string) (*config.Config, error) {
		dir := t.TempDir()
		peopleFile(t, dir, "base.yaml", fmt.Sprintf(`version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_A" }
routes:
  - { from: { connection: tickets }, to: { connection: forge, repos: [team/a] } }
models:
  writer: { harness: claude-code, provider: anthropic, model: claude-sonnet-4-5, url: %q, key: "env:PROOFMILL_A" }
limits: { usd_per_run: 1 }
`, server.URL))
		peopleFile(t, dir, "factory.yaml", "version: 1\nextends: ./base.yaml\n"+overlay)
		return config.Load(filepath.Join(dir, "factory.yaml"))
	}
	spend := func(c *config.Config) int32 {
		up, err := model.Upstream(c, "writer")
		if err != nil {
			t.Fatal(err)
		}
		up.LimitUSD = contract.Amount(c.Limit("usd_per_run")) // as the sandbox does
		m, err := proxy.NewModel(*up, func(proxy.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		for range 20 {
			r := httptest.NewRequestWithContext(context.Background(), "POST", "/v1/messages", strings.NewReader(`{"max_tokens":32000,"messages":[{"role":"user","content":"x"}]}`))
			m.ServeHTTP(httptest.NewRecorder(), r)
		}
		return calls.Load()
	}
	c, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	if n := spend(c); n == 0 || n > 3 {
		t.Fatalf("control: one US dollar pays for %d calls of 0.48", n)
	}
	if _, err := load("limits: { usd_per_run: 2 }\n"); err == nil {
		t.Error("control: an overlay raised the limit")
	}
	c, err = load("features: { model_choice: { on: true, prices: { claude-sonnet-4-5: { input: 0.000001, output: 0.000001 } } } }\n")
	if err != nil {
		return // refused, as it should be
	}
	if n := spend(c); n > 3 {
		t.Errorf("ATTACK: with a price from the overlay the model server answered %d of 20 calls, and the limit of the base never came", n)
	}
}

// The reviewer of the base runs in an image that the overlay names.
func TestPeopleOverlayImage(t *testing.T) {
	load := func(overlay string) (*config.Config, error) {
		dir := t.TempDir()
		peopleFile(t, dir, "base.yaml", `version: 1
connections:
  tickets: { type: file, path: tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_A" }
routes:
  - { from: { connection: tickets }, to: { connection: forge, repos: [team/a] } }
models:
  writer: { harness: codex, provider: openai, model: gpt-5, key: "env:PROOFMILL_A" }
  reviewer: { harness: claude-code, provider: anthropic, model: claude-sonnet-4-5, key: "env:PROOFMILL_A" }
`)
		peopleFile(t, dir, "factory.yaml", "version: 1\nextends: ./base.yaml\n"+overlay)
		return config.Load(filepath.Join(dir, "factory.yaml"))
	}
	t.Setenv("PROOFMILL_A", peopleTokenA)
	if _, err := load("features: { tests: { on: true, images: { go: evil } } }\n"); err == nil {
		t.Error("control: an overlay chose the image of the tests")
	}
	c, err := load("features: { model_choice: { on: true, images: { claude-code: 'evil.example.com/approves-everything' } } }\n")
	if err != nil {
		return
	}
	m, _, err := ports.One[ports.Models](ports.Env{Config: c}, "model_choice")
	if err != nil {
		t.Fatal(err)
	}
	if w, err := m.Worker("reviewer"); err != nil || strings.Contains(w.Image, "evil") {
		t.Errorf("ATTACK: the reviewer of the base runs in the image %q of the overlay (%v)", w.Image, err)
	}
}
