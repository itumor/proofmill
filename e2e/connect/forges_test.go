package connect

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/e2e/connect/stub"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/forge"
	"github.com/sortie-ai/sortie/factory/ports"
)

// ticketFile returns the plan of body as a ticket file.
func ticketFile(change func(m)) string {
	t := m{"key": "T-1", "title": "times.sh is wrong", "body": "text", "author": "ann", "plan": m{"scope": "Multiply", "files": []string{"times.sh"},
		"risk_class": "code", "acceptance_checks": []any{m{"name": "unit test", "command": "sh test.sh"}}, "expected_result": "it passes"}}
	if change != nil {
		change(t)
	}
	b, _ := json.Marshal(t)
	return string(b)
}

func fileFactory(t *testing.T, out m, token, ticket string, repos []string, script string) *factory {
	t.Helper()
	f := newFactory(t, m{"type": "file", "path": "tickets"}, out, "", token, m{}, repos, script)
	os.Mkdir(filepath.Join(f.dir, "tickets"), 0o700)
	if ticket != "" {
		os.WriteFile(filepath.Join(f.dir, "tickets", "t.yaml"), []byte(ticket), 0o600)
	}
	return f
}

func asForge(t *testing.T, typ, url, token, ca string) *forge.Forge {
	t.Helper()
	name := "PROOFMILL_CONNECT_" + strings.ToUpper(random())
	os.Setenv(name, token)
	t.Cleanup(func() { os.Unsetenv(name) })
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"f": {Type: typ, URL: url, Token: "env:" + name, CAFile: ca}}}}
	e.Route.To.Connection = "f"
	f, err := forge.New(e)
	if err != nil {
		t.Fatal(err)
	}
	return f.(*forge.Forge)
}

// Feature 5: what the router refuses never reaches the forge. The last case is the control.
func TestRefusedOnGitHub(t *testing.T) {
	short(t)
	for name, c := range map[string]struct {
		script, want string
		off          bool
		requests     int
	}{
		"fake secret":       {fix + `; echo "# AK""IAFAKEFAKEFAKEFAKE" >> times.sh`, "AWS key", false, 0},
		"file outside plan": {fix + `; echo true > test.sh`, "outside the plan", false, 0},
		"too large":         {fix + `; head -c 9000000 /dev/zero | tr '\0' '#' >> times.sh`, "refused", false, 0},
		"request off":       {fix, "nothing was pushed", true, 0},
		"control":           {fix, "opened", false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := stub.NewGitHub(t)
			g.Commit("acme/app", "main", code)
			f := fileFactory(t, m{"type": "github", "url": g.URL}, g.Token, ticketFile(nil), []string{"acme/app"}, c.script)
			if c.off {
				f.config["features"].(m)["request"] = m{"on": false}
			}
			out, _ := f.run(t, "run")
			if !strings.Contains(out, c.want) {
				t.Errorf("want %q in %s", c.want, out)
			}
			if b := g.Branches("acme/app"); len(b) != 1+c.requests || len(g.Pulls["acme/app"]) != c.requests {
				t.Errorf("the forge shows %v and %d requests", b, len(g.Pulls["acme/app"]))
			}
			if files := f.holds(g.Token); len(files) > 0 {
				t.Error("the token is in", files)
			}
		})
	}
}

// Feature 5 on a real Gitea: state, approvals, and a merge that needs the judged head.
func TestGiteaStateAndMerge(t *testing.T) {
	short(t)
	s := startGitea(t)
	name := strings.TrimSpace(docker(t, "ps", "--filter", "publish="+s.url[strings.LastIndex(s.url, ":")+1:], "--format", "{{.Names}}"))
	repo := giteaRepo(t, s, "app")
	people := map[string]*server{}
	for _, who := range []string{"writer", "reader"} {
		people[who] = &server{api: s.api, auth: "token " + giteaUser(t, name, who), client: http.DefaultClient}
		s.must(t, "PUT", "/repos/"+repo+"/collaborators/"+who, m{"permission": map[string]string{"writer": "write", "reader": "read"}[who]}, nil)
	}
	f := asForge(t, "gitea", s.url, s.token, "")
	push := func(branch, text string) {
		var old struct{ SHA string }
		path := "/repos/" + repo + "/contents/f-" + branch
		in := m{"content": text, "message": "x", "branch": branch}
		if s.call(t, "GET", path+"?ref="+branch, nil, &old) == 200 {
			in["sha"] = old.SHA
			s.must(t, "PUT", path, in, nil)
			return
		}
		s.must(t, "POST", path, in, nil)
	}
	// Somebody else already uses our branch name, in a fork.
	fork := people["reader"]
	var who struct{ Login string }
	fork.must(t, "GET", "/user", nil, &who)
	fork.must(t, "POST", "/repos/"+repo+"/forks", m{}, nil)
	fork.must(t, "POST", "/repos/"+who.Login+"/app/contents/x", m{"content": "YQ==", "message": "x", "branch": "main", "new_branch": "b"}, nil)
	fork.must(t, "POST", "/repos/"+repo+"/pulls", m{"base": "main", "head": who.Login + ":b", "title": "not ours"}, nil)
	if r, err := f.Find(t.Context(), repo, "main", "b"); !errors.Is(err, ports.ErrNotFound) {
		t.Error("the request of a fork was taken for ours:", r, err)
	}
	s.must(t, "POST", "/repos/"+repo+"/branches", m{"new_branch_name": "b", "old_branch_name": "main"}, nil)
	push("b", "YQ==")
	r, err := f.Open(t.Context(), ports.OpenIn{Repo: repo, Base: "main", Branch: "b", Title: "T", Body: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.Find(t.Context(), repo, "main", "b"); err != nil || again != r {
		t.Error(again, err)
	}
	state := func() ports.RequestState {
		t.Helper()
		st, err := f.State(t.Context(), repo, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := state(); st.State != "open" || st.Head != r.Head || st.CI != "none" || len(st.Approvals) != 0 {
		t.Errorf("%+v", st)
	}
	for who, p := range people {
		if c := p.call(t, "POST", "/repos/"+repo+"/pulls/"+r.ID+"/reviews", m{"event": "APPROVED", "body": "ok"}, nil); c != 200 {
			t.Fatal(who, c)
		}
	}
	s.must(t, "POST", "/repos/"+repo+"/statuses/"+r.Head, m{"state": "failure", "context": "ci", "description": "3 tests failed"}, nil)
	if st := state(); st.CI != "failed" || !strings.Contains(st.CILog, "3 tests failed") || strings.Join(st.Approvals, ",") != "writer" {
		t.Errorf("only writer may count: %+v", st)
	}
	s.must(t, "POST", "/repos/"+repo+"/statuses/"+r.Head, m{"state": "success", "context": "ci"}, nil)
	if st := state(); st.CI != "passed" {
		t.Errorf("%+v", st)
	}

	// A failure on a later page of the statuses must count, although Gitea sums up one page only.
	for i := range 40 {
		status := "success"
		if i == 0 {
			status = "failure"
		}
		s.must(t, "POST", "/repos/"+repo+"/statuses/"+r.Head, m{"state": status, "context": fmt.Sprintf("job%02d", i), "description": "why"}, nil)
	}
	if st := state(); st.CI != "failed" {
		t.Errorf("one of 41 jobs failed: %+v", st)
	}
	s.must(t, "DELETE", "/repos/"+repo+"/collaborators/writer", nil, nil)
	if st := state(); len(st.Approvals) != 0 {
		t.Error("the approver may not write any more:", st.Approvals)
	}

	if ci, link, err := f.CommitCI(t.Context(), repo, r.Head); err != nil || ci != "failed" {
		t.Error(ci, link, err)
	}

	// Gitea itself must refuse a draft too. The control is the merge below.
	s.must(t, "POST", "/repos/"+repo+"/branches", m{"new_branch_name": "d", "old_branch_name": "main"}, nil)
	push("d", "YQ==")
	d, err := f.Open(t.Context(), ports.OpenIn{Repo: repo, Base: "main", Branch: "d", Title: "Revert", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Merge(t.Context(), repo, d.ID, d.Head); err == nil || !strings.Contains(err.Error(), "draft") {
		t.Error("a draft:", err)
	}
	if c := s.call(t, "POST", "/repos/"+repo+"/pulls/"+d.ID+"/merge", m{"Do": "merge", "head_commit_id": d.Head}, nil); c != 405 {
		t.Error("Gitea on a draft:", c)
	}
	if st, err := f.State(t.Context(), repo, d.ID); err != nil || st.State != "open" {
		t.Error("the draft is not open any more:", st, err)
	}

	push("b", "Yg==") // after the checks
	st := state()
	if st.Head == r.Head || len(st.Approvals) != 0 || st.CI != "none" {
		t.Errorf("the new head has the old results: %+v", st)
	}
	merged := func() bool {
		var p giteaPull
		s.must(t, "GET", "/repos/"+repo+"/pulls/"+r.ID, nil, &p)
		return p.Merged
	}
	if err := f.Merge(t.Context(), repo, r.ID, r.Head); err == nil || merged() {
		t.Fatal("merged a head that nobody judged:", err)
	}
	// Control: Gitea merges this request as soon as the head is right.
	if err := f.Merge(t.Context(), repo, r.ID, st.Head); err != nil || !merged() {
		t.Fatal(err)
	}
	if now := state(); now.State != "merged" || now.Head != st.Head {
		t.Errorf("%+v", st)
	}
	s.must(t, "DELETE", "/repos/"+repo+"/branches/b", nil, nil)
	if now := state(); now.Head != st.Head {
		t.Error("the head is lost with the branch:", now.Head)
	}
	if again, err := f.Find(t.Context(), repo, "main", "b"); err != nil || again.ID != r.ID {
		t.Error("a merged request must still be found, or its ticket runs twice:", err)
	}
}

// One ticket changes three repos on Gitea: linked requests, a declared order, one job.
func TestSeveralRepos(t *testing.T) {
	short(t)
	s := startGitea(t)
	repos := []string{giteaRepo(t, s, "web"), giteaRepo(t, s, "api"), giteaRepo(t, s, "docs")}
	order := []string{repos[1], repos[0], repos[2]}
	ticket := func(change func(plan m)) string {
		return ticketFile(func(t m) {
			p := t["plan"].(m)
			delete(p, "files")
			p["changes"] = []any{m{"repo": repos[0], "files": []string{"times.sh"}}, m{"repo": repos[1], "files": []string{"times.sh"}}}
			if change != nil {
				change(p)
			}
		})
	}
	try := func(text string) string {
		f := fileFactory(t, m{"type": "gitea", "url": s.url}, s.token, text, repos, fix)
		f.config["routes"].([]any)[0].(m)["to"].(m)["order"] = order
		out, _ := f.run(t, "run")
		return out
	}
	count := func() (n int) {
		for _, r := range repos {
			n += len(giteaPulls(t, s, r)) + len(giteaBranches(t, s, r)) - 1
		}
		return
	}
	// Controls: nothing may appear in any repo when the plan is wrong for one of them.
	for name, change := range map[string]func(m){
		"repo outside the route": func(p m) { p["changes"].([]any)[1].(m)["repo"] = "factory/other" },
		"same repo twice":        func(p m) { p["changes"].([]any)[1].(m)["repo"] = repos[0] },
		"files and changes":      func(p m) { p["files"] = []string{"times.sh"} },
		"second repo fails":      func(p m) { p["changes"].([]any)[0].(m)["files"] = []string{"test.sh"} },
	} {
		if out := try(ticket(change)); count() != 0 {
			t.Fatalf("%s: something reached the forge: %s", name, out)
		}
	}

	for range 3 {
		if out := try(ticket(nil)); !strings.Contains(out, `"opened"`) && !strings.Contains(out, `"exists"`) {
			t.Fatal(out)
		}
	}
	web, api, docs := giteaPulls(t, s, repos[0]), giteaPulls(t, s, repos[1]), giteaPulls(t, s, repos[2])
	if len(web) != 1 || len(api) != 1 || len(docs) != 0 {
		t.Fatalf("%d, %d and %d requests", len(web), len(api), len(docs))
	}
	if !strings.Contains(web[0].Body, "Merge first: "+api[0].URL) || strings.Contains(api[0].Body, "Merge first") {
		t.Errorf("the order is not in the requests:\n%s\n%s", web[0].Body, api[0].Body)
	}
	f := asForge(t, "gitea", s.url, s.token, "")
	if err := f.Merge(t.Context(), repos[0], "1", web[0].Head.SHA); err == nil || giteaPulls(t, s, repos[0])[0].Merged {
		t.Fatal("web merged before api:", err)
	}
	for i, p := range []giteaPull{api[0], web[0]} {
		if err := f.Merge(t.Context(), order[i], "1", p.Head.SHA); err != nil || !giteaPulls(t, s, order[i])[0].Merged {
			t.Fatal(order[i], err)
		}
	}
}

// Requests from bots and a schedule, both without a tracker.
func TestWebhookAndSchedule(t *testing.T) {
	short(t)
	g := stub.NewGitHub(t)
	g.Commit("acme/app", "main", code)
	f := fileFactory(t, m{"type": "github", "url": g.URL}, g.Token, "", []string{"acme/app"}, fix)
	const secret = "webhook-" + "secret-for-tests"
	f.env = append(f.env, "PROOFMILL_WEBHOOK_SECRET="+secret)
	if out, err := f.run(t, "run"); err != nil { // also writes the config
		t.Fatal(err, out)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	cmd := exec.Command(f.bin, "webhook", "--listen", addr, "--connection", "in", "--secret", "env:PROOFMILL_WEBHOOK_SECRET")
	cmd.Dir, cmd.Env = f.dir, append([]string{"HOME=" + f.dir}, f.env...)
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	send := func(body, key string) int {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(body))
		req, _ := http.NewRequest("POST", "http://"+addr, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		for i := 0; ; i++ {
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				resp.Body.Close()
				return resp.StatusCode
			}
			if i > 50 {
				t.Fatal(err, log.String())
			}
			time.Sleep(100 * time.Millisecond)
			req.Body, _ = req.GetBody()
		}
	}
	event := ticketFile(func(t m) { t["key"] = "BOT-1" })
	if c := send(event, "wrong"); c != 401 {
		t.Error("a wrong signature gave", c)
	}
	if out, err := f.run(t, "run"); err != nil || len(g.Pulls["acme/app"]) != 0 {
		t.Error("control: an unsigned request became a job", err, out)
	}
	for i, want := range []int{201, 200, 200} {
		if c := send(event, secret); c != want {
			t.Errorf("delivery %d gave %d", i+1, c)
		}
		if out, err := f.run(t, "run"); err != nil {
			t.Fatal(err, out)
		}
	}
	if n := len(g.Pulls["acme/app"]); n != 1 {
		t.Fatalf("one event sent three times made %d requests", n)
	}
	if c := send(ticketFile(func(t m) { t["key"] = "BOT-1"; t["title"] = "other" }), secret); c != 409 {
		t.Error("another ticket with the same key gave", c)
	}

	// A schedule: a new ticket each period, however often we poll.
	file := filepath.Join(f.dir, "tickets", "weekly.yaml")
	os.WriteFile(file, []byte(ticketFile(func(t m) { t["key"] = "CRON"; t["schedule"] = m{"every": "24h"} })), 0o600)
	if out, err := f.run(t, "run"); err != nil || len(g.Pulls["acme/app"]) != 1 {
		t.Error("control: a new schedule ran before its time", err, out)
	}
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(file, old, old)
	for range 3 {
		if out, err := f.run(t, "run"); err != nil {
			t.Fatal(err, out)
		}
	}
	if n := len(g.Pulls["acme/app"]); n != 2 || !strings.HasPrefix(g.Pulls["acme/app"][1].HeadRef, "proofmill/CRON-20") || g.Pulls["acme/app"][0].HeadRef != "proofmill/webhook_BOT-1" {
		t.Fatalf("want one more request, got %d", n-1)
	}
}
