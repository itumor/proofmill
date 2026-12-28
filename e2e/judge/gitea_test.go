package judge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/contract"
)

// forge is a real Gitea in a container that listens on this machine only.
type forge struct{ url, token string }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func startGitea(t *testing.T) *forge {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	f := &forge{url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	name := "proofmill-quality-gitea-" + strings.ToLower(rand.Text()[:8])
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	docker(t, "run", "-d", "--name", name, "--label", "proofmill.ws=quality", "-p", fmt.Sprintf("127.0.0.1:%d:3000", port),
		"-e", "GITEA__security__INSTALL_LOCK=true", "-e", "GITEA__database__DB_TYPE=sqlite3", "-e", "GITEA__server__ROOT_URL="+f.url+"/",
		"-e", "GITEA__server__OFFLINE_MODE=true", "-e", "GITEA__actions__ENABLED=false", "gitea/gitea:1.24-rootless")
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
		if resp, err := http.Get(f.url + "/api/healthz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(end) {
			t.Fatal("Gitea did not start: " + docker(t, "logs", "--tail", "20", name))
		}
	}
	docker(t, "exec", name, "gitea", "admin", "user", "create", "--username", "factory", "--password", rand.Text()+"a1", "--email", "factory@example.com", "--admin", "--must-change-password=false")
	out := docker(t, "exec", name, "gitea", "admin", "user", "generate-access-token", "--username", "factory", "--scopes", "all", "--raw")
	f.token = out[strings.LastIndexAny(out, "\n ")+1:]
	return f
}

func (f *forge) call(method, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, _ := http.NewRequest(method, f.url+"/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "token "+f.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if b, err = io.ReadAll(resp.Body); err != nil || resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %.300s %w", method, path, resp.StatusCode, b, err)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (f *forge) must(t *testing.T, method, path string, in, out any) {
	t.Helper()
	if err := f.call(method, path, in, out); err != nil {
		t.Fatal(err)
	}
}

type obj = map[string]any

type pull struct {
	Number      int
	State, Body string
	Head        struct{ Ref, SHA string }
}

func (f *forge) pulls(t *testing.T, repo string) (out []pull) {
	t.Helper()
	f.must(t, "GET", "/repos/factory/"+repo+"/pulls?state=all", nil, &out)
	return
}

func (f *forge) repo(t *testing.T, name string, code files) {
	t.Helper()
	f.must(t, "POST", "/user/repos", obj{"name": name, "auto_init": true, "default_branch": "main"}, nil)
	var all []obj
	for _, p := range slices.Sorted(maps.Keys(code)) {
		all = append(all, obj{"operation": "create", "path": p, "content": base64.StdEncoding.EncodeToString([]byte(code[p]))})
	}
	f.must(t, "POST", "/repos/factory/"+name+"/contents", obj{"files": all, "message": "code", "branch": "main"}, nil)
	f.must(t, "POST", "/repos/factory/"+name+"/labels", obj{"name": "factory", "color": "#00ff00"}, nil)
	// Somebody else's issue, so that the numbers do not start with the first ticket.
	f.must(t, "POST", "/repos/factory/"+name+"/issues", obj{"title": "not for the factory", "body": "a question"}, nil)
}

// issue makes a ticket with a plan, as a person writes it, and returns its number.
func (f *forge) issue(t *testing.T, repo, title, class, check string, names []string) int {
	t.Helper()
	var labels []struct {
		ID   int
		Name string
	}
	f.must(t, "GET", "/repos/factory/"+repo+"/labels", nil, &labels)
	list, _ := json.Marshal(names)
	body := fmt.Sprintf("Please.\n\n```yaml\nproofmill-plan:\n  scope: %s\n  files: %s\n  risk_class: %s\n  acceptance_checks:\n    - { name: file is there, command: %q }\n  expected_result: it works\n```\n", title, list, class, check)
	var made struct{ Number int }
	f.must(t, "POST", "/repos/factory/"+repo+"/issues", obj{"title": title, "body": body, "labels": []int{labels[0].ID}}, &made)
	return made.Number
}

// packed is a shell command that writes files, for a worker without a model.
func packed(t *testing.T, code files) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, name := range slices.Sorted(maps.Keys(code)) {
		w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(code[name])), Typeflag: tar.TypeReg})
		w.Write([]byte(code[name]))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	z.Close()
	return "echo " + base64.StdEncoding.EncodeToString(b.Bytes()) + " | base64 -d | tar -xzf -"
}

// Whole jobs as a user has them: the binary, a factory.yaml, and tickets that Gitea numbers. For
// each pack a good change becomes one request, and each bad one is stopped by the check that is
// there for it, after one repair round that did not help. Then the ways back to the writer: the
// output of a test, and the CI of the forge.
func TestNumberedTicketToRequest(t *testing.T) {
	needs(t, "go", "gosec", "node", "browser", "python", "bandit", "opentofu", "conftest", "helm", "ansible", "gitleaks")
	dir := t.TempDir()
	bin := filepath.Join(dir, "proofmill")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/sortie").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	f := startGitea(t)

	type want struct {
		repo, kind, evidence, says string // evidence that stops it; empty: it becomes a request
		number, rounds             int
	}
	var jobs []*want
	var routes []obj
	script := "t=$(cat ../job/ticket.json)\ncase $t in\n"
	add := func(repo, kind, evidence, says string, rounds int, first files, body string) {
		names := slices.Sorted(maps.Keys(first))
		title := "case " + repo + " " + kind + " end"
		w := &want{repo: repo, kind: kind, evidence: evidence, says: says, rounds: rounds}
		w.number = f.issue(t, repo, title, "code", "test -s "+names[0], names)
		jobs = append(jobs, w)
		script += "*'" + title + "'*) " + body + " ;;\n"
	}
	route := func(repo, pack string) {
		routes = append(routes, obj{"from": obj{"connection": "gitea", "labels": []string{"factory"}}, "to": obj{"connection": "gitea", "repos": []string{"factory/" + repo}}, "pack": []string{pack}})
	}
	for _, p := range []struct{ pack, test, testSays, check, checkSays string }{
		{"go", "go: go test", "--- FAIL: TestTotal", "go: gosec", "weak cryptographic primitive"},
		{"node", "node: node test", "not ok", "node: browser", "index.html: script error"},
		{"python", "python: python tests", "FAIL: test_nothing_to_order", "python: bandit", "shell=True"},
		{"terraform", "terraform: tofu validate", "var.queue", "terraform: infrastructure plan", "is in the plan of the base and gone"},
		{"helm", "helm: helm lint", "quoted", "helm: rendered manifests", "container shop is privileged"},
		{"ansible", "ansible: ansible syntax", "rolls", "ansible: ansible-lint", "command-instead-of-module"},
	} {
		sample := func(name string) files { return folder(t, filepath.Join("testdata/samples", p.pack, name)) }
		f.repo(t, p.pack, sample("base"))
		route(p.pack, p.pack)
		add(p.pack, "good", "", "", 1, sample("good"), packed(t, sample("good")))
		add(p.pack, "bad-test", p.test, p.testSays, 2, sample("bad-test"), packed(t, sample("bad-test")))
		add(p.pack, "bad-check", p.check, p.checkSays, 2, sample("bad-check"), packed(t, sample("bad-check")))
	}
	sample := func(name string) files { return folder(t, filepath.Join("testdata/samples/go", name)) }
	right := plus(sample("base"), files{"price.go": strings.Replace(sample("base")["price.go"], "// Total returns", "// Total adds up and returns", 1)})
	fixed := files{"price.go": right["price.go"]}
	f.repo(t, "repair", sample("base"))
	route("repair", "go")
	// The writer sees the output of the test that failed, not only that one did.
	add("repair", "again", "", "", 2, fixed, "if grep -q -e '--- FAIL: TestTotal' ../job/feedback.txt; then "+packed(t, fixed)+"; else "+packed(t, sample("bad-test"))+"; fi")
	f.repo(t, "ci", plus(sample("base"), files{".gitea/workflows/test.yml": "on: [push]\n"}))
	route("ci", "go")
	add("ci", "late", "", "", 2, fixed, "if grep -q 'wants more words' ../job/feedback.txt; then "+packed(t, fixed)+"; else "+packed(t, files{"price.go": right["price.go"] + "\n// words\n"})+"; fi")
	f.repo(t, "ci-red", plus(sample("base"), files{".gitea/workflows/test.yml": "on: [push]\n"}))
	route("ci-red", "go")
	add("ci-red", "never", "", "", 2, fixed, "date +%s%N | sed 's|^|// |' >> price.go")
	script += "*) exit 9 ;;\nesac\n"

	cfg, err := json.MarshalIndent(obj{"version": 1,
		"connections": obj{"gitea": obj{"type": "gitea", "url": f.url, "token": "env:PROOFMILL_JUDGE_GITEA"}},
		"routes":      routes,
		"features":    obj{"sandbox": obj{"on": true, "provider": "docker", "image": alpine, "command": []string{"sh", "-c", script}}},
		"limits":      obj{"repair_rounds": 1, "parallel": 4, "open_requests": 20}}, "", " ")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "factory.yaml"), cfg, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	host, _ := exec.Command("docker", "context", "inspect", "-f", "{{.Endpoints.docker.Host}}").Output()
	proofmill := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, bin, args...)
		c.Dir = dir
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DOCKER_HOST=" + strings.TrimSpace(string(host)), "PROOFMILL_JUDGE_GITEA=" + f.token}
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := proofmill("doctor"); err != nil {
		t.Fatal(err, out)
	}

	// The CI of the forge: the first head of "ci" fails and the second one passes, "ci-red" never does.
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		heads := map[string]bool{}
		for ctx.Err() == nil {
			for _, repo := range []string{"ci", "ci-red"} {
				var open []pull
				if f.call("GET", "/repos/factory/"+repo+"/pulls?state=all", nil, &open) != nil || len(open) == 0 || heads[open[0].Head.SHA] {
					continue
				}
				state := "failure"
				if repo == "ci" && heads[repo] {
					state = "success"
				}
				if f.call("POST", "/repos/factory/"+repo+"/statuses/"+open[0].Head.SHA, obj{"state": state, "context": "ci", "description": "price.go wants more words"}, nil) == nil {
					heads[repo], heads[open[0].Head.SHA] = true, true
				}
			}
			time.Sleep(time.Second)
		}
	}()
	out, err := proofmill("run")
	if err == nil {
		t.Error("run ends with 0, although jobs were refused:", out)
	}
	again, _ := proofmill("run")
	stop()
	<-done

	log, err := audit.Open(filepath.Join(dir, "data", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	records, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range jobs {
		t.Run(w.repo+"/"+w.kind, func(t *testing.T) {
			key := fmt.Sprintf("factory-%s-%d", w.repo, w.number)
			rounds, evidence := 0, []contract.Evidence(nil)
			for _, r := range records {
				if r.Action == "round" && r.Job == key {
					rounds++
					var d struct{ Evidence []contract.Evidence }
					if err := json.Unmarshal(r.Detail, &d); err != nil {
						t.Fatal(err)
					}
					evidence = d.Evidence
				}
			}
			if rounds != w.rounds {
				t.Errorf("%d rounds, want %d", rounds, w.rounds)
			}
			var mine []pull
			for _, p := range f.pulls(t, w.repo) {
				if p.Head.Ref == "proofmill/"+key {
					mine = append(mine, p)
				}
			}
			if w.evidence == "" {
				if len(mine) != 1 || mine[0].State != "open" || !strings.Contains(mine[0].Body, fmt.Sprintf("/factory/%s/issues/%d", w.repo, w.number)) {
					t.Errorf("want one open request that names its ticket: %+v\n%s\n%s", mine, result{evidence: evidence}.show(), out)
				}
				return
			}
			if len(mine) != 0 {
				t.Errorf("a request was opened: %+v", mine)
			}
			i := slices.IndexFunc(evidence, func(e contract.Evidence) bool { return e.Result == "failed" })
			if i < 0 || evidence[i].Name != w.evidence || !strings.Contains(evidence[i].Summary+evidence[i].Log, w.says) {
				t.Errorf("want %q to stop it with %q, got\n%s", w.evidence, w.says, result{evidence: evidence}.show())
			}
		})
	}
	if !strings.Contains(out, "no repair round is left") {
		t.Error("the red CI of ci-red did not end its job:", out)
	}
	if t.Failed() {
		t.Logf("first run:\n%s\nsecond run:\n%s", out, again)
	}
}
