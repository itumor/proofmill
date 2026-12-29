package connect

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/ports"
)

// GitLab Community Edition 19.6.4, by digest.
const gitlabImage = "gitlab/gitlab-ce:19.6.4-ce.0@sha256:1479c25f46fd57b3aee2f4075180b8d12545f4675c160f5f2d30ca07f8e027ed"

// A commit through the API holds one Puma thread while Gitaly asks Puma for permission, so the
// default of 4 threads locks up when 4 tests commit at once.
const gitlabSettings = `external_url "https://localhost:%d"
letsencrypt["enable"] = false
nginx["redirect_http_to_https"] = false
registry["enable"] = false
gitlab_kas["enable"] = false
prometheus_monitoring["enable"] = false
puma["worker_processes"] = 0
puma["max_threads"] = 16
sidekiq["concurrency"] = 5
postgresql["shared_buffers"] = "128MB"
gitlab_rails["usage_ping_enabled"] = false
gitlab_rails["gravatar_enabled"] = false
`

// The certificate authority and its key exist only inside the container.
const gitlabStart = `set -e; d=/etc/gitlab/ssl; mkdir -p $d; cd $d
if [ ! -f ca.crt ]; then
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=proofmill connect test CA" -keyout ca.key -out ca.crt
openssl req -newkey rsa:2048 -nodes -subj "/CN=localhost" -keyout localhost.key -out l.csr
printf 'subjectAltName=DNS:localhost,IP:127.0.0.1\nbasicConstraints=CA:FALSE\n' > l.ext
openssl x509 -req -in l.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 2 -extfile l.ext -out localhost.crt
fi
exec /assets/init-container`

// startGitLab needs about 4 GB of memory and three minutes. PROOFMILL_CONNECT_GITLAB names a
// container that an earlier run left with PROOFMILL_CONNECT_KEEP=1, to try things faster.
func startGitLab(t *testing.T) (s *server, ca string) {
	t.Helper()
	name := os.Getenv("PROOFMILL_CONNECT_GITLAB")
	if name == "" {
		port := freePort(t)
		args := []string{"-p", fmt.Sprintf("127.0.0.1:%d:%d", port, port), "--memory", "4g", "--shm-size", "256m",
			"-e", "GITLAB_OMNIBUS_CONFIG=" + fmt.Sprintf(gitlabSettings, port), "--entrypoint", "/bin/bash", gitlabImage, "-c", gitlabStart}
		if os.Getenv("PROOFMILL_CONNECT_KEEP") != "" {
			name = "proofmill-connect-gitlab-" + random()
			docker(t, append([]string{"run", "-d", "--name", name, "--label", "proofmill.ws=connect"}, args...)...)
			t.Log("kept:", name)
		} else {
			name = container(t, "gitlab", args...)
		}
	}
	_, port, _ := strings.Cut(strings.Split(docker(t, "port", name), "\n")[0], "127.0.0.1:")
	ca = filepath.Join(t.TempDir(), "ca.crt")
	s = &server{url: "https://localhost:" + port, api: "https://localhost:" + port + "/api/v4"}
	wait(t, name, 20*time.Minute, func() bool {
		if s.client == nil {
			pem, err := exec.Command("docker", "exec", name, "cat", "/etc/gitlab/ssl/ca.crt").Output()
			pool := x509.NewCertPool()
			if err != nil || !pool.AppendCertsFromPEM(pem) {
				return false
			}
			os.WriteFile(ca, pem, 0o600)
			s.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}, Timeout: 3 * time.Minute}
		}
		resp, err := s.client.Get(s.url + "/users/sign_in")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	s.token = "glpat-" + random() + random()
	docker(t, "exec", "-e", "TOKEN="+s.token, name, "gitlab-rails", "runner",
		`t = User.find_by_username("root").personal_access_tokens.create!(scopes: ["api", "sudo"], name: "test", expires_at: 1.day.from_now); t.set_token(ENV["TOKEN"]); t.save!`)
	s.auth = "Bearer " + s.token
	return s, ca
}

// person makes a user with a token.
func (s *server) person(t *testing.T, name string) (id int, as *server) {
	t.Helper()
	name += "-" + random()
	var u struct{ ID int }
	s.must(t, "POST", "/users", m{"username": name, "name": name, "email": name + "@example.com", "password": random() + "-" + random(), "skip_confirmation": true}, &u)
	var tok struct{ Token string }
	s.must(t, "POST", fmt.Sprintf("/users/%d/impersonation_tokens", u.ID), m{"name": "t", "scopes": []string{"api"}, "expires_at": time.Now().Add(24 * time.Hour).Format("2006-01-02")}, &tok)
	return u.ID, &server{url: s.url, api: s.api, client: s.client, token: tok.Token, auth: "Bearer " + tok.Token}
}

type mr struct {
	IID         int
	State       string
	Description string
	SHA         string
	Labels      []string
	URL         string `json:"web_url"`
	Source      int    `json:"source_project_id"`
	Target      int    `json:"target_project_id"`
}

// Feature 15: whole jobs against GitLab CE with a private CA, a custom port and nested groups.
func TestGitLab(t *testing.T) {
	if os.Getenv("PROOFMILL_E2E_GITLAB") != "1" {
		t.Skip("GitLab CE needs about 4 GB of memory: set PROOFMILL_E2E_GITLAB=1 to run this test")
	}
	s, ca := startGitLab(t)

	var top, sub, deep struct {
		ID   int
		Path string `json:"full_path"`
	}
	s.must(t, "POST", "/groups", m{"name": "acme", "path": "acme-" + random()}, &top)
	s.must(t, "POST", "/groups", m{"name": "platform", "path": "platform", "parent_id": top.ID}, &sub)
	s.must(t, "POST", "/groups", m{"name": "apps", "path": "apps", "parent_id": sub.ID}, &deep)
	botID, bot := s.person(t, "factory")
	annID, ann := s.person(t, "ann")
	strangerID, stranger := s.person(t, "stranger")
	s.must(t, "POST", fmt.Sprintf("/groups/%d/members", top.ID), m{"user_id": botID, "access_level": 40}, nil)
	s.must(t, "POST", fmt.Sprintf("/groups/%d/members", top.ID), m{"user_id": annID, "access_level": 30}, nil)
	s.must(t, "POST", fmt.Sprintf("/groups/%d/members", top.ID), m{"user_id": strangerID, "access_level": 20}, nil) // Reporter

	project := func(t *testing.T, name string) (path, id string) {
		t.Helper()
		s.must(t, "POST", "/projects", m{"name": name, "namespace_id": deep.ID, "default_branch": "main", "initialize_with_readme": true}, nil)
		path = deep.Path + "/" + name
		id = "/projects/" + url.PathEscape(path)
		var actions []any
		for f, text := range code {
			actions = append(actions, m{"action": "create", "file_path": f, "content": text})
		}
		s.must(t, "POST", id+"/repository/commits", m{"branch": "main", "commit_message": "add", "actions": actions}, nil)
		return
	}
	mrs := func(t *testing.T, id string) (out []mr) {
		t.Helper()
		s.must(t, "GET", id+"/merge_requests?state=all&order_by=created_at&sort=asc", nil, &out)
		return
	}
	branches := func(t *testing.T, id string) (n int) {
		t.Helper()
		var b []any
		s.must(t, "GET", id+"/repository/branches", nil, &b)
		return len(b)
	}
	out := func() m { return m{"type": "gitlab", "url": s.url, "ca_file": ca} }

	// Ticket and code are in one project.
	t.Run("a GitLab issue becomes one request", func(t *testing.T) {
		t.Parallel()
		path, id := project(t, "one")
		var issue struct{ IID int }
		// The quick actions must stay text, in the issue and in the request.
		ann.must(t, "POST", id+"/issues", m{"title": "times.sh is wrong", "labels": "factory", "description": strings.Replace(body, "Bye.", "/close", 1)}, &issue)
		s.must(t, "PUT", fmt.Sprintf("%s/issues/%d", id, issue.IID), m{"state_event": "reopen", "add_labels": "factory"}, nil)
		in := out()
		in["path"] = path
		f := newFactory(t, in, out(), bot.token, bot.token, m{"labels": []string{"factory"}}, []string{path}, fix)
		if o, err := f.run(t, "doctor"); err != nil {
			t.Fatal(err, o)
		}
		// Control: without the private CA nothing connects.
		delete(f.config["connections"].(m)["out"].(m), "ca_file")
		if o, err := f.run(t, "doctor"); err == nil || !strings.Contains(o, "certificate") {
			t.Error("connected without the CA:", o)
		}
		f.config["connections"].(m)["out"] = m{"type": "gitlab", "url": s.url, "ca_file": ca, "token": "env:PROOFMILL_OUT"}
		for i := range 3 {
			if o, err := f.run(t, "run"); err != nil {
				t.Fatal(err, o)
			}
			var now struct{ Labels []string }
			s.must(t, "GET", fmt.Sprintf("%s/issues/%d", id, issue.IID), nil, &now)
			if i == 0 && strings.Join(now.Labels, ",") != "proofmill-review" {
				t.Error("labels", now.Labels)
			}
			s.must(t, "PUT", fmt.Sprintf("%s/issues/%d", id, issue.IID), m{"labels": "factory"}, nil)
			if i == 1 {
				f.forget(t)
			}
		}
		list := mrs(t, id)
		if len(list) != 1 || list[0].State != "opened" || branches(t, id) != 2 {
			t.Fatalf("%+v", list)
		}
		if !strings.Contains(list[0].Description, "3 times 4 is 12") || !strings.Contains(list[0].Description, "Patch SHA-256") {
			t.Error(list[0].Description)
		}
		if files := f.holds(bot.token); len(files) > 0 {
			t.Error("the token is in", files)
		}
	})

	t.Run("one ticket over many runs", func(t *testing.T) {
		t.Parallel()
		path, _ := project(t, "Life_Cycle.1")
		devID, dev := s.person(t, "dev") // the guide says that Developer is enough
		s.must(t, "POST", fmt.Sprintf("/groups/%d/members", top.ID), m{"user_id": devID, "access_level": 30}, nil)
		lifecycle(t, s.gitlabPlace(t, path, out, dev))
	})

	tea := startGitea(t)
	lab := func(name string) func(t *testing.T) place {
		return func(t *testing.T) place {
			path, _ := project(t, name+"_"+random())
			return s.gitlabPlace(t, path, out, bot)
		}
	}
	for name, c := range map[string]struct {
		from func(*testing.T) source
		to   func(*testing.T) target
	}{
		"jira data center to gitlab": {jiraSource(false), nil}, "jira cloud to gitlab": {jiraSource(true), nil}, "linear to gitlab": {linearSource, nil}, "github to gitlab": {githubSource, nil},
		"gitea to gitlab":  {func(t *testing.T) source { return giteaPlace(t, tea, "Tickets_2").source(t) }, nil},
		"gitlab to gitea":  {nil, func(t *testing.T) target { return giteaPlace(t, tea, "Code.2").target() }},
		"gitlab to github": {nil, githubTarget}, "gitlab to another project": {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.from == nil {
				c.from = func(t *testing.T) source { return lab("Tickets.2")(t).source(t) }
			}
			if c.to == nil {
				c.to = func(t *testing.T) target { return lab("Code.2")(t).target() }
			}
			pair(t, c.from(t), c.to(t))
		})
	}

	t.Run("more tickets than one page", func(t *testing.T) { // not parallel: it sets a variable
		path, _ := project(t, "many")
		manyTickets(t, s.gitlabPlace(t, path, out, bot))
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		path, id := project(t, "refused")
		for want, script := range map[string]string{"AWS key": fix + `; echo "# AK""IAFAKEFAKEFAKEFAKE" >> times.sh`, "outside the plan": fix + `; echo true > test.sh`} {
			f := fileFactory(t, out(), bot.token, ticketFile(nil), []string{path}, script)
			if o, _ := f.run(t, "run"); !strings.Contains(o, want) || len(mrs(t, id)) != 0 || branches(t, id) != 1 {
				t.Errorf("%s: %s", want, o)
			}
		}
		// Control and quick actions: the same ticket with a good worker, and orders for GitLab in it.
		text := ticketFile(func(tk m) { tk["plan"].(m)["expected_result"] = "x\n/close\n/merge\n/approve" })
		if o, err := fileFactory(t, out(), bot.token, text, []string{path}, fix+"; echo '/close'").run(t, "run"); err != nil {
			t.Fatal(err, o)
		}
		if l := mrs(t, id); len(l) != 1 || l[0].State != "opened" {
			t.Errorf("%+v", l)
		}
		if _, err := asForge(t, "gitlab", s.url, stranger.token, ca).Base(t.Context(), path); err == nil {
			t.Error("a Reporter may not push, but the check passed")
		}
	})

	t.Run("state and merge", func(t *testing.T) {
		t.Parallel()
		path, id := project(t, "merge")
		f := asForge(t, "gitlab", s.url, bot.token, ca)
		made := map[string]bool{} // GitLab's own list of branches can lag
		commit := func(branch, file string) {
			t.Helper()
			in := m{"branch": branch, "commit_message": "x", "actions": []any{m{"action": "create", "file_path": file, "content": "x"}}}
			if !made[branch] {
				in["start_branch"], made[branch] = "main", true
			}
			s.must(t, "POST", id+"/repository/commits", in, nil)
		}
		commit("b", "one")
		r, err := f.Open(t.Context(), ports.OpenIn{Repo: path, Base: "main", Branch: "b", Title: "T", Body: "B"})
		if err != nil || r.Head == "" {
			t.Fatal(r, err)
		}
		if again, err := f.Find(t.Context(), path, "main", "b"); err != nil || again.URL != r.URL {
			t.Error(again, err)
		}
		state := func() ports.RequestState {
			t.Helper()
			st, err := f.State(t.Context(), path, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			return st
		}
		eventually(t, "the end of GitLab's own check", func() bool { return state().CI != "pending" })
		if st := state(); st.State != "open" || st.Head != r.Head || st.CI != "none" || len(st.Approvals) != 0 {
			t.Errorf("%+v", st)
		}
		var me struct{ Username string }
		ann.must(t, "GET", "/user", nil, &me)
		// GitLab records the first version in the background. An approval before that does not count.
		eventually(t, "the first version", func() bool {
			var v []any
			s.must(t, "GET", id+"/merge_requests/"+r.ID+"/versions", nil, &v)
			return len(v) > 0
		})
		eventually(t, "the right to approve", func() bool {
			return ann.call(t, "POST", id+"/merge_requests/"+r.ID+"/approve", m{}, nil) == 201
		})
		stranger.call(t, "POST", id+"/merge_requests/"+r.ID+"/approve", m{}, nil) // a Reporter; GitLab decides if it takes it
		if st := state(); strings.Join(st.Approvals, ",") != me.Username {
			t.Errorf("want the approval of %s only: %v", me.Username, st.Approvals)
		}
		s.must(t, "POST", id+"/statuses/"+r.Head, m{"state": "failed", "name": "ci", "ref": "b"}, nil)
		eventually(t, "a failed pipeline", func() bool { return state().CI == "failed" })

		// The CI of a commit is asked for after a merge, so only a pipeline of main counts.
		if ci, link, err := f.CommitCI(t.Context(), path, r.Head); err != nil || ci != "none" {
			t.Error("the pipeline of the branch counts for main:", ci, link, err)
		}
		var tip struct{ Commit struct{ ID string } }
		s.must(t, "GET", id+"/repository/branches/main", nil, &tip)
		s.must(t, "POST", id+"/statuses/"+tip.Commit.ID, m{"state": "failed", "name": "ci", "ref": "main"}, nil)
		eventually(t, "a failed pipeline of main", func() bool {
			ci, link, err := f.CommitCI(t.Context(), path, tip.Commit.ID)
			return err == nil && ci == "failed" && strings.Contains(link, "/pipelines/")
		})

		// GitLab itself must refuse a draft too. The control is the merge below.
		commit("d", "draft")
		d, err := f.Open(t.Context(), ports.OpenIn{Repo: path, Base: "main", Branch: "d", Title: "Revert", Draft: true})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "the end of GitLab's check of the draft", func() bool {
			st, err := f.State(t.Context(), path, d.ID)
			return err == nil && st.CI != "pending"
		})
		if err := f.Merge(t.Context(), path, d.ID, d.Head); err == nil || !strings.Contains(err.Error(), "draft") {
			t.Error("a draft:", err)
		}
		if c := s.call(t, "PUT", id+"/merge_requests/"+d.ID+"/merge", m{"sha": d.Head}, nil); c != 405 && c != 422 {
			t.Error("GitLab on a draft:", c)
		}
		if st, err := f.State(t.Context(), path, d.ID); err != nil || st.State != "open" {
			t.Error("the draft is not open any more:", st, err)
		}

		commit("b", "two")
		eventually(t, "the new head", func() bool { return state().Head != r.Head })
		st := state()
		if len(st.Approvals) != 0 {
			t.Error("the approval of the old head still counts:", st.Approvals)
		}
		if st.CI == "failed" || st.CI == "passed" {
			t.Error("the CI result of the old head still counts:", st.CI)
		}
		if err := f.Merge(t.Context(), path, r.ID, r.Head); err == nil || mrs(t, id)[0].State != "opened" {
			t.Fatal("merged a head that nobody judged:", err)
		}
		if err := f.Merge(t.Context(), path, r.ID, st.Head); err != nil || mrs(t, id)[0].State != "merged" {
			t.Fatal("control: the right head must merge:", err)
		}
		if now := state(); now.State != "merged" || now.Head != st.Head {
			t.Errorf("after the merge: %+v", now)
		}
	})

	t.Run("one Jira ticket, two GitLab repos", func(t *testing.T) {
		t.Parallel()
		web, webID := project(t, "jira-web")
		api, apiID := project(t, "jira-api")
		jiraToGitLab(t, s, ca, bot.token, web, api, func(repo string) []mr { return mrs(t, map[string]string{web: webID, api: apiID}[repo]) })
	})

	t.Run("two repos and a fork", func(t *testing.T) {
		t.Parallel()
		web, webID := project(t, "web")
		api, apiID := project(t, "api")
		// Somebody else already uses our branch name, in a fork.
		var fork struct {
			ID     int
			Status string `json:"import_status"`
		}
		s.must(t, "PUT", webID, m{"forking_access_level": "enabled", "visibility": "private"}, nil)
		stranger.must(t, "POST", webID+"/fork", m{}, &fork)
		forkID := fmt.Sprintf("/projects/%d", fork.ID)
		eventually(t, "the fork", func() bool {
			stranger.must(t, "GET", forkID, nil, &fork)
			return fork.Status == "finished"
		})
		var target struct{ ID int }
		s.must(t, "GET", webID, nil, &target)
		stranger.must(t, "POST", forkID+"/repository/commits", m{"branch": "proofmill/T-1", "start_branch": "main", "commit_message": "x",
			"actions": []any{m{"action": "create", "file_path": "x", "content": "x"}}}, nil)
		stranger.must(t, "POST", forkID+"/merge_requests", m{"source_branch": "proofmill/T-1", "target_branch": "main", "target_project_id": target.ID, "title": "not ours"}, nil)

		text := ticketFile(func(tk m) {
			p := tk["plan"].(m)
			delete(p, "files")
			p["changes"] = []any{m{"repo": web, "files": []string{"times.sh"}}, m{"repo": api, "files": []string{"times.sh"}}}
		})
		fac := fileFactory(t, out(), bot.token, text, []string{web, api}, fix)
		fac.config["routes"].([]any)[0].(m)["to"].(m)["order"] = []string{api, web}
		if o, err := fac.run(t, "run"); err != nil || !strings.Contains(o, `"opened"`) {
			t.Fatal(err, o)
		}
		var ours []mr
		for _, x := range mrs(t, webID) {
			if x.Source == x.Target {
				ours = append(ours, x)
			}
		}
		first := mrs(t, apiID)
		if len(ours) != 1 || len(first) != 1 || !strings.Contains(ours[0].Description, "Merge first: "+first[0].URL) {
			t.Fatalf("%+v %+v", ours, first)
		}
		f := asForge(t, "gitlab", s.url, bot.token, ca)
		if err := f.Merge(t.Context(), web, fmt.Sprint(ours[0].IID), ours[0].SHA); err == nil || !strings.Contains(err.Error(), "must merge first") {
			t.Error("web merged before api:", err)
		}
		for _, x := range []struct {
			repo string
			mr
		}{{api, first[0]}, {web, ours[0]}} {
			if err := f.Merge(t.Context(), x.repo, fmt.Sprint(x.IID), x.SHA); err != nil {
				t.Error(x.repo, err)
			}
		}
	})
}

// eventually waits for GitLab's background jobs, which take minutes when the machine is busy.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(4 * time.Minute); !ok(); time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatal("no sign of ", what)
		}
	}
}
