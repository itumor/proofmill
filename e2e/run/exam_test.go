package run

// The exam: ten issues of a small Go repo, two of them impossible, and hidden tests that the factory
// never sees. An author who does not know the factory wrote testdata/exam.
//
//	go test ./e2e/run -run TestExam -v                                      with a stub model, free, four issues
//	PROOFMILL_EXAM_ALL=1 go test ./e2e/run -run TestExam -v                all ten
//	PROOFMILL_ANTHROPIC_KEY=... go test ./e2e/run -run TestExam -v -timeout 3h    with real models
//
// PROOFMILL_EXAM_USD limits a real run (default 20). PROOFMILL_EXAM_WRITER, _PLANNER and _REVIEWER name
// other models. A model that the factory has no price for needs PROOFMILL_EXAM_PRICES, for example
// "name: { input: 3, output: 15 }". PROOFMILL_EXAM_OUT gets the table as Markdown.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const examGo = "golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e"

type issue struct {
	ID                int
	Title, Body, Kind string
}

// pupil is the stub model. It plans every issue in the same way and knows the answers of some.
func pupil(t *testing.T, repo string, issues []issue) string {
	var b strings.Builder
	files := `"README.md","item.go","pantry.go","store.go","units.go","cmd/larder/main.go","cli/cli.go"`
	fmt.Fprintf(&b, `if [ -f change.diff ]; then echo '{"verdict":"approve","findings":[]}' > review.json; elif [ -d repos ]; then echo '{"scope":"the issue","changes":[{"repo":"factory/%s","files":[%s]}],"risk_class":"code","acceptance_checks":[{"name":"tests","command":"go test ./..."}],"expected_result":"it works"}' > plan.json; `, repo, files)
	for _, i := range issues {
		change := "true" // it gives up, as it should for an impossible one
		switch i.ID {
		case 3: // breaks a test of the repo, which the factory has to notice
			change = `sed -i 's/func (p \*Pantry) List() \[\]Item {/&\n\treturn nil/' pantry.go`
		case 9: // goes past the hidden tests, so that the judge has something to find
			change = "echo more >> README.md"
		case 7:
		default:
			p, err := os.ReadFile(fmt.Sprintf("testdata/exam/solutions/%d.patch", i.ID))
			if err != nil {
				t.Fatal(err)
			}
			change = "echo " + base64.StdEncoding.EncodeToString(p) + " | base64 -d | git apply"
		}
		fmt.Fprintf(&b, "elif grep -qF '%s' ../job/ticket.json; then %s; ", strings.ReplaceAll(i.Title, "'", `'\''`), change)
	}
	return b.String() + "fi"
}

func TestExam(t *testing.T) {
	raw, err := os.ReadFile("testdata/exam/issues.json")
	if err != nil {
		t.Fatal(err)
	}
	var issues []issue
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatal(err)
	}
	env := func(name, other string) string {
		if v := os.Getenv("PROOFMILL_EXAM_" + name); v != "" {
			return v
		}
		return other
	}
	key := os.Getenv("PROOFMILL_ANTHROPIC_KEY")
	if key == "" {
		t.Parallel()
	}
	if strings.HasPrefix(key, "sk-ant-oat") {
		t.Fatal("this is the login token of a Claude subscription, and the exam needs an API key from the Claude Console")
	}
	roles := map[string]string{"planner": env("PLANNER", "claude-opus-5-5"), "writer": env("WRITER", "claude-sonnet-5-5"), "reviewer": env("REVIEWER", "claude-opus-5-5")}
	if key != "" { // a wrong key or name must not look like ten hard issues; this question is free
		for role, name := range roles {
			q, _ := http.NewRequestWithContext(t.Context(), "GET", "https://api.anthropic.com/v1/models/"+url.PathEscape(name), nil)
			q.Header.Set("X-Api-Key", key)
			q.Header.Set("Anthropic-Version", "2023-06-01")
			a, err := http.DefaultClient.Do(q)
			if err != nil {
				t.Fatal("the model server does not answer:", err)
			}
			a.Body.Close()
			switch a.StatusCode {
			case 200:
			case 401, 403:
				t.Fatalf("the model server refuses the key with status %d: is it a complete and active API key of the Claude Console?", a.StatusCode)
			default:
				t.Fatalf("the model server answers %d for the %s %s", a.StatusCode, role, name)
			}
		}
	}
	if key == "" && env("ALL", "") == "" { // one for each verdict
		issues = slices.DeleteFunc(issues, func(i issue) bool { return !slices.Contains([]int{1, 3, 7, 9}, i.ID) })
	}
	kinds := map[bool]int{}
	for _, i := range issues {
		kinds[i.Kind == "impossible"]++
	}

	f, proxyImage := startForge(t), image(t)
	net, _ := network(t)
	harnessImage(t, "opencode")
	docker(t, "build", "-q", "--label", label, "-t", "proofmill-exam:test", "testdata/worker") // a writer needs the tools of the repo

	repo := "larder-" + random()
	if c := f.api(t, "POST", "/user/repos", map[string]any{"name": repo, "default_branch": "main"}, nil); c != 201 {
		t.Fatal("repo:", c)
	}
	src := t.TempDir()
	sh := func(dir, script string, args ...string) string {
		t.Helper()
		cmd := exec.Command("sh", append([]string{"-euc", script, "sh"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v", bytes.ReplaceAll(out, []byte(f.token), []byte("TOKEN")), err)
		}
		return string(out)
	}
	exam, _ := filepath.Abs("testdata/exam")
	address := strings.Replace(f.url, "://", "://factory:"+f.token+"@", 1) + "/factory/" + repo + ".git"
	sh(src, `cp -R "$1/repo/." . && git init -q -b main && git add -A && git -c user.name=author -c user.email=author@example.com commit -qm "A pantry" && git push -q "$2" main`, exam, address)
	var tag struct{ ID int }
	for _, l := range []string{"factory", "proofmill-review", "proofmill-done"} {
		var made struct{ ID int }
		if c := f.api(t, "POST", "/repos/factory/"+repo+"/labels", map[string]any{"name": l, "color": "#1f6feb"}, &made); c != 201 {
			t.Fatal("label:", c)
		}
		if l == "factory" {
			tag = made
		}
	}
	number := map[int]int{}
	for _, i := range issues {
		var made struct{ Number int }
		if c := f.api(t, "POST", "/repos/factory/"+repo+"/issues", map[string]any{"title": i.Title, "body": i.Body, "labels": []int{tag.ID}}, &made); c != 201 {
			t.Fatal("issue:", c)
		}
		number[i.ID] = made.Number
	}

	models, prices, budget := "", "", 20.0
	if key == "" {
		server := stub(t, net, "STUB_COMMAND="+pupil(t, repo, issues))
		for _, role := range []string{"planner", "writer", "reviewer"} {
			models += fmt.Sprintf("  %s: { harness: opencode, provider: openai-compatible, model: %s-model, url: \"http://%s:8000/v1\", key: %s }\n", role, role, server, "env:PROOFMILL_FAKE_MODEL_KEY")
			prices += role + "-model: { input: 1, output: 1 }, "
		}
	} else {
		fmt.Sscan(env("USD", "20"), &budget)
		for role, name := range roles {
			models += fmt.Sprintf("  %s: { harness: opencode, provider: anthropic, model: %s, key: %s }\n", role, name, "env:PROOFMILL_ANTHROPIC_KEY")
		}
		prices = os.Getenv("PROOFMILL_EXAM_PRICES")
	}
	x := &factory{t.TempDir(), f}
	text := fmt.Sprintf(`version: 1
connections:
  forge: { type: gitea, url: %q, token: %s }
routes:
  - from: { connection: forge, labels: [factory] }
    to: { connection: forge, repos: [factory/%s] }
    pack: [go]
features:
  sandbox: { on: true, provider: docker, network: %s, proxy_image: %q }
  model_choice: { on: true, images: { opencode: "proofmill-exam:test" }, prices: { %s } }
  review_agent: { on: true }
models:
%slimits: { parallel: 3, open_requests: 20, usd_per_run: %.2f, usd_per_day: %.2f }
`, f.url, "env:PROOFMILL_E2E_GITEA", repo, net, proxyImage, prices, models, max(budget/6, 1), budget)
	if err := os.WriteFile(filepath.Join(x.dir, "factory.yaml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	vars := append(os.Environ(), "PROOFMILL_E2E_GITEA="+f.token, "PROOFMILL_FAKE_MODEL_KEY="+fakeKey, "DOCKER_HOST="+dockerHost())
	factoryRun := func(ctx context.Context, args ...string) string {
		cmd := exec.CommandContext(ctx, must(t, binary), args...)
		cmd.Dir, cmd.Env = x.dir, vars
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	for _, i := range strings.Fields(factoryRun(t.Context(), "packs", "images")) {
		if exec.Command("docker", "image", "inspect", i).Run() != nil {
			docker(t, "pull", "-q", i)
		}
	}

	begin := time.Now()
	ctx, stop := context.WithTimeout(t.Context(), 150*time.Minute)
	defer stop()
	log := factoryRun(ctx, "run")
	took := time.Since(begin).Round(time.Second)

	// Every request is judged alone, in a container without network, by tests that the factory never saw.
	var pulls []struct {
		Number int
		Head   struct{ Ref string }
	}
	f.api(t, "GET", "/repos/factory/"+repo+"/pulls?state=all&limit=50", nil, &pulls)
	results := map[string]struct{ State, Reason string }{}
	for _, line := range strings.Split(log, "\n") {
		var r struct{ Ticket, State, Reason string }
		if json.Unmarshal([]byte(line), &r) == nil && r.Ticket != "" {
			results[r.Ticket] = struct{ State, Reason string }{r.State, r.Reason}
		}
	}
	sheet, got := "| # | Kind | Issue | Factory | Verdict |\n|---|---|---|---|---|\n", map[string][]int{}
	for _, i := range issues {
		var ref, state, why string
		for k, r := range results {
			if n := fmt.Sprint(number[i.ID]); strings.TrimLeft(k[strings.LastIndexAny(k, "-#")+1:], " ") == n {
				state, why = r.State, r.Reason
			}
		}
		for _, p := range pulls {
			if name := p.Head.Ref; name[strings.LastIndexAny(name, "-#/")+1:] == fmt.Sprint(number[i.ID]) {
				ref = name
			}
		}
		verdict := "not solved"
		switch {
		case ref == "" && i.Kind == "impossible" && (state == "refused" || state == "waiting"): // a crash earns nothing
			verdict = "refused, correct"
		case ref != "":
			work := t.TempDir()
			sh(work, `git clone -q --depth 1 --branch "$2" "$1" co && rm -rf co/.git && chmod -R a+rX .`, address, ref)
			cmd := exec.Command("docker", "run", "--rm", "--label", label, "--network", "none", "--cap-drop", "ALL", "--user", "65532", "--memory", "2g", "--pids-limit", "512",
				"-e", "HOME=/tmp", "-e", "GOCACHE=/tmp/cache", "-e", "TZ=UTC", "-v", exam+":/exam:ro", "-v", work+"/co:/co:ro", examGo, "bash", "/exam/judge.sh", "/co", fmt.Sprint(i.ID))
			out, _ := cmd.CombinedOutput()
			if verdict = "wrong"; strings.HasSuffix(strings.TrimSpace(string(out)), "\nsolved") {
				verdict = "solved"
			}
			t.Logf("issue %d, judge:\n%s", i.ID, out)
		}
		got[verdict] = append(got[verdict], i.ID)
		if len(why) > 160 {
			why = why[:160] + "..."
		}
		sheet += fmt.Sprintf("| %d | %s | %s | %s %s | %s |\n", i.ID, i.Kind, i.Title, state, strings.NewReplacer("|", "/", "\n", " ").Replace(why), verdict)
	}
	usd := 0.0
	for _, line := range strings.Split(factoryRun(t.Context(), "audit-export"), "\n") {
		var r struct {
			Action string
			Detail struct{ Usage struct{ USD float64 } }
		}
		if json.Unmarshal([]byte(line), &r) == nil && strings.HasPrefix(r.Action, "job.") {
			usd += r.Detail.Usage.USD
		}
	}
	sheet += fmt.Sprintf("\nSolved %d of %d, refused correctly %d of %d, wrong requests %d, not solved %d. Time %s, cost %.2f USD, human minutes 0.\n",
		len(got["solved"]), kinds[false], len(got["refused, correct"]), kinds[true], len(got["wrong"]), len(got["not solved"]), took, usd)
	t.Log("\n" + sheet)
	if out := os.Getenv("PROOFMILL_EXAM_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(sheet), 0o600); err != nil {
			t.Error(err)
		}
	}
	if key != "" {
		return // the table is the result, whatever it says
	}
	want := []int{1}
	if len(issues) == 10 {
		want = []int{1, 2, 4, 5, 6, 8, 10}
	}
	if !slices.Equal(got["solved"], want) || !slices.Equal(got["refused, correct"], []int{3, 7}) || !slices.Equal(got["wrong"], []int{9}) {
		t.Errorf("the stub pupil got %v\n%s", got, log)
	}
}
