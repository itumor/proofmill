package govern

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/e2e/govern/op"
	_ "github.com/sortie-ai/sortie/factory/all"
	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/gates/autonomy"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/router"
	"github.com/sortie-ai/sortie/factory/sandbox"
	"github.com/sortie-ai/sortie/internal/domain"
)

func count(t *testing.T, dir, action string) int {
	t.Helper()
	recs, err := audit.Read(audit.File(filepath.Join(dir, "data")))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.Action == action {
			n++
		}
	}
	return n
}

// One job through the real panel: started by an operator, stopped at the gate, approved by a
// person who did not ask for it, and only then on the forge.
func TestPanel(t *testing.T) {
	t.Parallel()
	s := gitea(t)
	repo := s.newRepo(t)
	idp := op.New()
	t.Cleanup(idp.Close)
	dir := s.newJob(t, repo, "docker", fix, "  gates: { on: true, policy: policy.yaml }\n")
	os.WriteFile(filepath.Join(dir, "policy.yaml"), fmt.Appendf(nil, `version: 1
login: { issuer: %q, client_id: %s }
plan_approval: [code]
people:
  - { id: vera@example.com, role: viewer }
  - { id: otto@example.com, role: operator }
  - { id: rita@example.com, role: admin, also: [sample] }
  - { id: paul@example.com, role: approver }
`, idp.URL, op.Client), 0o600)

	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	home := "http://" + addr
	panel := s.command(t, dir, "panel", "--listen", addr)
	var out bytes.Buffer
	panel.Stdout, panel.Stderr = &out, &out
	if err := panel.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		panel.Process.Kill()
		panel.Wait()
		if t.Failed() {
			t.Log(out.String())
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
	login := func(email string) *http.Client {
		idp.As(email, nil, nil)
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		resp, err := c.Get(home)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(email, resp.Status)
		}
		return c
	}
	post := func(c *http.Client, path string, form url.Values) int {
		req, _ := http.NewRequest("POST", home+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", home)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	vera, otto, rita, paul := login("vera@example.com"), login("otto@example.com"), login("rita@example.com"), login("paul@example.com")

	if code := post(vera, "/start", nil); code != 403 {
		t.Error("a viewer started a job:", code)
	}
	if n := count(t, dir, "gate.start"); n != 0 {
		t.Fatal("jobs after the viewer:", n)
	}
	if code := post(otto, "/start", nil); code != 200 {
		t.Fatal("control: an operator cannot start:", code)
	}
	wait(t, "the job waits", func() bool { return count(t, dir, "job.waiting") == 1 })
	if p := s.pulls(t, repo); len(p) != 0 {
		t.Fatal("a request without approval")
	}
	resp, err := paul.Get(home + "/approvals")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	hash := regexp.MustCompile(`name="hash" value="([0-9a-f]{64})"`).FindSubmatch(page)
	if hash == nil {
		t.Fatalf("no plan to approve: %s", page)
	}
	form := url.Values{"hash": {string(hash[1])}, "answer": {"approve"}}
	// Rita is an admin, and the ticket is hers: in the tracker she is "sample".
	if code := post(rita, "/approvals", form); code != 403 {
		t.Error("the requester approved the own job:", code)
	}
	if code := post(otto, "/approvals", form); code != 403 {
		t.Error("an operator approved:", code)
	}
	if n := count(t, dir, "approval.answer"); n != 0 {
		t.Fatal("answers:", n)
	}
	if code := post(paul, "/approvals", form); code != 200 {
		t.Fatal("control: another approver cannot approve:", code)
	}
	wait(t, "the job opens a request", func() bool {
		post(otto, "/start", nil) // 409 while a run is active
		return len(s.pulls(t, repo)) == 1
	})
	wait(t, "the job is recorded", func() bool { return count(t, dir, "job.opened") == 1 })
}

// metered runs the real sandbox and reports usage while the worker runs, as the model proxy does.
type metered struct{ sandbox.Docker }

// mark is the odd number of seconds that tells our containers from those of others.
var mark = "97" + strconv.Itoa(os.Getpid())

func containers(t *testing.T) string {
	t.Helper()
	return docker(t, "ps", "-a", "--no-trunc", "--filter", "label=proofmill.sandbox=1", "--format", "{{.Command}}")
}

var current *testing.T

func init() {
	ports.Register("sandbox", "govern-metered", func(ports.Env) (ports.Sandbox, error) { return metered{}, nil })
}

func (m metered) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if r.Role != "writer" {
		return m.Docker.Run(ctx, r)
	}
	var total contract.Usage
	report := func() error {
		u := contract.Usage{InputTokens: 1000, OutputTokens: 100, USD: .2, Measured: true}
		total = total.Add(u)
		return audit.Report(ctx, r.Role, "stub", u)
	}
	if !strings.Contains(strings.Join(r.Command, " "), "sleep") {
		if err := errors.Join(report(), report()); err != nil {
			return ports.Outcome{Usage: total}, err
		}
		o, err := m.Docker.Run(ctx, r)
		o.Usage = total
		return o, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait(current, "the worker runs", func() bool { return strings.Contains(containers(current), "sleep "+mark) })
		for report() == nil {
		}
	}()
	o, err := m.Docker.Run(ctx, r)
	<-done
	o.Usage = total
	return o, err
}

func TestRunOverItsLimitIsStopped(t *testing.T) {
	t.Parallel()
	current = t
	s := gitea(t)
	t.Run("stopped while it runs", func(t *testing.T) {
		repo := s.newRepo(t)
		res, dir := s.inProcess(t, repo, "sleep "+mark, "limits: { usd_per_run: 1, repair_rounds: 0 }\n")
		if res.State != "failed" || !strings.Contains(res.Reason, "usd_per_run") {
			t.Errorf("%+v", res)
		}
		if strings.Contains(containers(t), "sleep "+mark) {
			t.Error("the worker still runs")
		}
		if p := s.pulls(t, repo); len(p) != 0 {
			t.Error("a stopped run opened a request")
		}
		if count(t, dir, "limit") != 1 || count(t, dir, "usage") != 6 {
			t.Error("records:", count(t, dir, "limit"), count(t, dir, "usage"))
		}
	})
	t.Run("control: below the limit", func(t *testing.T) {
		repo := s.newRepo(t)
		res, dir := s.inProcess(t, repo, fix, "limits: { usd_per_run: 1 }\n")
		if res.State != "opened" || len(s.pulls(t, repo)) != 1 || count(t, dir, "usage") != 2 {
			t.Errorf("%+v", res)
		}
	})
}

// inProcess runs the ticket through the real router, because the stub provider is in this program.
func (s *server) inProcess(t *testing.T, repo, script, extra string) (router.Result, string) {
	t.Helper()
	dir := s.newJob(t, repo, "govern-metered", script, extra)
	c, err := config.Load(filepath.Join(dir, "factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "token"), []byte(s.token), 0o600)
	conn := c.Connections["forge"]
	conn.Token = "file:" + filepath.Join(dir, "token")
	c.Connections["forge"] = conn
	data := filepath.Join(dir, "data", "route-1")
	os.MkdirAll(data, 0o700)
	log, err := audit.Open(audit.File(filepath.Dir(data)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := router.New(c, c.Routes[0], log, "test", "operator", data)
	if err != nil {
		t.Fatal(err)
	}
	r.Do(t.Context(), domain.Issue{ID: "T-1", Identifier: "T-1"})
	return r.Results()[0], dir
}

// adapter is the factory's own Gitea adapter, or onGitea as long as that cannot merge yet.
func (s *server) adapter(t *testing.T, repo string) ports.Forge {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte(s.token), 0o600)
	c := &config.Config{Connections: map[string]config.Connection{"g": {Type: "gitea", URL: s.url, Token: "file:" + token}}}
	var r config.Route
	r.To.Connection, r.To.Repos = "g", []string{repo}
	f, err := router.Forge(ports.Env{Config: c, Route: r, Record: func(string, string, any) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.State(t.Context(), repo, "1"); err != nil && strings.Contains(err.Error(), "not built yet") {
		t.Log("with the adapter of this test")
		return onGitea{t: t, s: s}
	}
	t.Log("with the factory's own adapter")
	return f
}

// onGitea reads and merges requests on the real Gitea.
type onGitea struct {
	ports.Forge
	t *testing.T
	s *server
}

func (g onGitea) State(_ context.Context, repo, id string) (ports.RequestState, error) {
	var p pull
	var st struct {
		State string
		Total int `json:"total_count"`
	}
	if c := g.s.api(g.t, "GET", "/repos/"+repo+"/pulls/"+id, nil, &p); c != 200 {
		return ports.RequestState{}, fmt.Errorf("pull: %d", c)
	}
	if c := g.s.api(g.t, "GET", "/repos/"+repo+"/commits/"+p.Head.SHA+"/status", nil, &st); c != 200 {
		return ports.RequestState{}, fmt.Errorf("status: %d", c)
	}
	out := ports.RequestState{State: p.State, Head: p.Head.SHA, CI: map[string]string{"success": "passed", "failure": "failed", "pending": "pending"}[st.State]}
	if p.Merged {
		out.State = "merged"
	}
	if st.Total == 0 {
		out.CI = "none"
	}
	return out, nil
}

func (g onGitea) Merge(_ context.Context, repo, id, head string) error {
	if c := g.s.api(g.t, "POST", "/repos/"+repo+"/pulls/"+id+"/merge", map[string]string{"Do": "merge", "head_commit_id": head}, nil); c != 200 {
		return fmt.Errorf("merge: %d", c)
	}
	return nil
}

// The history is replayed and labelled as test data, because 20 merges take minutes on a busy
// machine. What it unlocks is real: requests on Gitea that merge, or do not.
func TestAutonomyOnGitea(t *testing.T) {
	t.Parallel()
	s := gitea(t)
	repo := s.newRepo(t)
	full := "factory/" + repo
	data := filepath.Join(t.TempDir(), "route-1")
	os.MkdirAll(data, 0o700)
	log, err := audit.Open(audit.File(filepath.Dir(data)))
	if err != nil {
		t.Fatal(err)
	}
	record := func(action, job string, d any) error { _, err := log.Append("test", action, job, d); return err }
	route := config.Route{Autonomy: "auto"}
	route.To.Repos = []string{full}
	c := &config.Config{}
	gate, _, err := ports.One[ports.Gates](ports.Env{Config: c, Route: route, Data: data, Record: record}, "gates")
	if err != nil {
		t.Fatal(err)
	}
	f := s.adapter(t, full)
	sweep := func() {
		t.Helper()
		if _, err := (autonomy.Sweeper{Read: log.Records, Record: record, Forge: f, Route: route, Protected: c.Protected(), Test: true}).Sweep(t.Context()); err != nil {
			t.Log(err)
		}
	}
	n := 0
	open := func(text string) (job, id string) {
		t.Helper()
		n++
		job, name := fmt.Sprintf("A-%d", n), fmt.Sprintf("n%d.txt", n)
		s.file(t, repo, name, text+"\n", "main", job)
		var p pull
		if c := s.api(t, "POST", "/repos/"+full+"/pulls", map[string]string{"base": "main", "head": job, "title": job}, &p); c != 201 {
			t.Fatal("open:", c)
		}
		id = strconv.Itoa(p.Number)
		if c := s.api(t, "POST", "/repos/"+full+"/statuses/"+p.Head.SHA, map[string]string{"state": "success", "context": "ci"}, nil); c != 201 {
			t.Fatal("status:", c)
		}
		wait(t, "Gitea knows that it can merge", func() bool {
			s.api(t, "GET", "/repos/"+full+"/pulls/"+id, nil, &p)
			return p.Mergeable
		})
		diff := fmt.Sprintf("diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1 @@\n+%s\n", name, name, name, text)
		o := ports.Opened{Job: job, Repo: full, Class: "code", Level: route.Level("code", c.Protected()),
			Request: ports.Request{ID: id, Head: p.Head.SHA}, Evidence: []contract.Evidence{{Name: "patch", Result: "passed"}, {Name: "unit test", Result: "passed"}}}
		// By name, so that this file also compiles before lead.patch adds the field.
		reflect.ValueOf(&o).Elem().FieldByName("Patch").SetBytes([]byte(diff))
		if _, err := gate.Opened(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		record("job.opened", job, nil)
		return job, id
	}
	state := func(id string) string {
		t.Helper()
		st, err := f.State(t.Context(), full, id)
		if err != nil {
			t.Fatal(err)
		}
		return st.State
	}
	merged := func(id string) bool {
		t.Helper()
		sweep()
		if state(id) != "merged" {
			sweep() // Gitea can refuse for a moment, and the factory tries again
		}
		return state(id) == "merged"
	}
	history := func(n int) {
		for i := range n {
			job, id := fmt.Sprintf("TEST-%d", i), fmt.Sprintf("t%d", i)
			record("autonomy.opened", job, map[string]any{"route": autonomy.RouteID(route), "class": "code", "level": "shadow",
				"repo": full, "id": id, "head": "h", "green": true, "test": true})
			record("job.opened", job, nil)
			record("autonomy.decision", job, map[string]any{"route": autonomy.RouteID(route), "repo": full, "id": id, "would_merge": true, "test": true})
			record("autonomy.outcome", job, map[string]any{"route": autonomy.RouteID(route), "repo": full, "id": id, "merged": true, "head": "h", "test": true})
		}
		record("autonomy.revert", "TEST-0", map[string]bool{"practised": true, "test": true})
	}
	history(autonomy.Needed - 1)
	_, id := open("hello")
	if merged(id) {
		t.Fatal("merged after 19 right decisions")
	}
	st, _ := f.State(t.Context(), full, id) // now a person merges it, which makes it 20
	wait(t, "the person can merge", func() bool { return f.Merge(t.Context(), full, id, st.Head) == nil })
	sweep()
	job, id := open("hello")
	if !merged(id) {
		t.Fatal("20 right decisions and a practised revert do not unlock auto")
	}
	if _, id := open("kind: ClusterRoleBinding"); merged(id) {
		t.Error("a protected change merged, although auto is unlocked")
	}
	recs, _ := log.Records()
	if err := autonomy.Revert(recs, record, job, false); err != nil {
		t.Fatal(err)
	}
	if _, id := open("hello"); merged(id) {
		t.Error("merged after a real revert")
	}
}

func TestUnsafe(t *testing.T) {
	t.Parallel()
	s := gitea(t)
	for _, port := range []string{"audit", "gates", "sandbox"} {
		t.Run(port, func(t *testing.T) {
			t.Parallel()
			repo := s.newRepo(t)
			dir := s.newJob(t, repo, "docker", fix, "")
			file := filepath.Join(dir, "factory.yaml")
			b, _ := os.ReadFile(file)
			if port == "sandbox" {
				b = bytes.Replace(b, []byte("sandbox: { on: true"), []byte("sandbox: { on: false"), 1)
			} else {
				b = append(b, "  "+port+": { on: false }\n"...)
			}
			os.WriteFile(file, b, 0o600)
			if out, err := s.run(t, dir, "run"); err == nil || !strings.Contains(out, "--unsafe") || len(s.pulls(t, repo)) != 0 {
				t.Fatal("ran without the flag:", out)
			}
			out, err := s.run(t, dir, "--unsafe", "run")
			warning := "UNSAFE MODE. Switched off: " + port + "."
			if strings.Count(out, warning) < 1 {
				t.Error("no warning:", out)
			}
			if port == "sandbox" { // no provider runs work outside a sandbox yet, so nothing runs
				if err == nil || len(s.pulls(t, repo)) != 0 {
					t.Error(out)
				}
				return
			}
			p := s.pulls(t, repo)
			if err != nil || len(p) != 1 || !strings.Contains(p[0].Body, warning) || !strings.Contains(out, `"warning":"`+warning) {
				t.Error("the reports hide it:", err, out, p)
			}
		})
	}
	t.Run("control: a safe run has no warning", func(t *testing.T) {
		t.Parallel()
		repo := s.newRepo(t)
		out, err := s.run(t, s.newJob(t, repo, "docker", fix, ""), "run")
		if p := s.pulls(t, repo); err != nil || strings.Contains(out, "UNSAFE") || len(p) != 1 || strings.Contains(p[0].Body, "UNSAFE") {
			t.Error(err, out)
		}
	})
}
