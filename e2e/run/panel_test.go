package run

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// browser is a person at the panel.
type browser struct {
	c    *http.Client
	home string
}

func (b browser) page(t testing.TB, path string, form url.Values) string {
	t.Helper()
	req, _ := http.NewRequest("GET", b.home+path, nil)
	if form != nil {
		req, _ = http.NewRequest("POST", b.home+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", b.home)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %s: %s", path, resp.Status, text)
	}
	return string(text)
}

var (
	input  = regexp.MustCompile(`<input[^>]*? name="([^"]+)"[^>]*? value="([^"]*)"`)
	choice = regexp.MustCompile(`(?s)<select[^>]*? name="([^"]+)".*?</select>`)
	chosen = regexp.MustCompile(`value="([^"]*)" selected`)
)

// filled is what a browser sends for the form on this page.
func filled(page string) url.Values {
	v := url.Values{}
	for _, m := range input.FindAllStringSubmatch(page, -1) {
		if strings.Contains(m[0], `type="checkbox"`) && !strings.Contains(m[0], " checked") {
			continue
		}
		v.Add(m[1], html.UnescapeString(m[2]))
	}
	for _, m := range choice.FindAllStringSubmatch(page, -1) {
		if on := chosen.FindStringSubmatch(m[0]); on != nil {
			v.Set(m[1], html.UnescapeString(on[1]))
		}
	}
	return v
}

// change fills in a form, reads the review and saves. It returns the review.
func (b browser) change(t testing.TB, path string, pairs ...string) string {
	t.Helper()
	form := filled(b.page(t, path, nil))
	for i := 0; i < len(pairs); i += 2 {
		form.Set(pairs[i], pairs[i+1])
	}
	form.Set("step", "check")
	review := b.page(t, path, form)
	form = filled(review)
	form.Set("step", "save")
	b.page(t, path, form)
	return review
}

// panel starts the panel for one person beside a run.
func (x *factory) panel(t testing.TB) browser {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(must(t, binary), "panel", "--local", "--listen", address)
	cmd.Dir, cmd.Stderr = x.dir, write
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + x.dir, "DOCKER_HOST=" + dockerHost(), "PROOFMILL_E2E_GITEA=" + x.f.token, "PROOFMILL_FAKE_MODEL_KEY=" + fakeKey}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	write.Close()
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	var said bytes.Buffer
	b := make([]byte, 500)
	for !strings.Contains(said.String(), "for a new one.") {
		n, err := read.Read(b)
		said.Write(b[:n])
		if err != nil {
			t.Fatal("no link: ", said.String())
		}
	}
	go io.Copy(io.Discard, read)
	jar, _ := cookiejar.New(nil)
	me := browser{&http.Client{Jar: jar}, "http://" + address}
	me.page(t, regexp.MustCompile(`/enter\?word=\w+`).FindString(said.String()), nil)
	return me
}

// Three jobs in one run. While the first is at work, the panel changes the model, and the second job
// starts beside it with the new one. Then the panel sets a low limit, and the third job stops at it.
// The first two spend more than that and still end well, because they began before.
func TestPanelDuringARun(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	proxyImage := image(t)
	harnessImage(t, "opencode")
	network, _ := network(t)
	server := stub(t, network, "STUB_COMMAND="+waiting(repair))
	repo := f.repo(t, 3)
	x := configured(t, f, f.url, repo, fmt.Sprintf("network: %s, proxy_image: %q", network, proxyImage),
		"  model_choice: { on: true, prices: { first-model: { input: 1000, output: 10 }, second-model: { input: 1000, output: 10 } } }\n",
		fmt.Sprintf(`models:
  writer: { harness: opencode, provider: openai-compatible, model: first-model, url: "http://%s:8000/v1", key: %s }
limits: { parallel: 1, repair_rounds: 0, usd_per_run: 1000, usd_per_day: 1000 }
`, server, "env:PROOFMILL_FAKE_MODEL_KEY"))
	for i := 1; i <= 3; i++ {
		x.ticket(t, i, ticket(i, "wrong result"))
	}
	calls := func(model string) int { return strings.Count(docker(t, "logs", server), `"model":"`+model+`"`) }

	cmd, out := x.start(t)
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
		if t.Failed() {
			t.Logf("%s\nmodel server: %s", out, docker(t, "logs", server))
		}
	}()
	until(t, func() bool { return working(x.workers(t)) == 1 })
	me := x.panel(t)
	me.change(t, "/setup/models", "model1", "second-model")
	if n := working(x.workers(t)); n != 1 || calls("second-model") != 0 {
		t.Fatal("control: only one job may run by now:", n)
	}
	review := me.change(t, "/setup/limits", "parallel", "2", "none_usd_per_run", "on", "none_usd_per_day", "on", "none_open_requests", "on",
		"worker_memory_mb", "1536", "worker_cpus", "0.5")
	for _, want := range []string{"from its next job on", "no limit", "nothing in the factory stops the cost"} {
		if !strings.Contains(review, want) {
			t.Error("the review does not say", want, review)
		}
	}
	until(t, func() bool { return working(x.workers(t)) == 2 })
	if old, now := calls("first-model"), calls("second-model"); old != 1 || now != 1 {
		t.Errorf("%d calls with the old model and %d with the new one", old, now)
	}
	sizes := map[string]int{}
	for _, id := range x.workers(t) {
		sizes[docker(t, "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}", id)]++
	}
	if sizes["1073741824 1000000000"] != 1 || sizes["1610612736 500000000"] != 1 {
		t.Error("one worker has the old size and one the new:", sizes)
	}
	me.change(t, "/setup/limits", "parallel", "3", "none_usd_per_run", "", "usd_per_run", "1.5")
	refused := `"reason":"[^"]*limit of 1.50 USD`
	record := func() string { b, _ := os.ReadFile(filepath.Join(x.dir, "data", "audit.jsonl")); return string(b) }
	until(t, func() bool { return regexp.MustCompile(refused).MatchString(record()) })
	if n := working(x.workers(t)); n != 2 {
		t.Fatal("the first two jobs are not under way, so the test proves nothing:", n)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go x.release(ctx, t)
	cmd.Wait()
	stop()
	if branches, pulls := f.seen(t, repo); len(branches) != 2 || len(pulls) != 2 {
		t.Errorf("%v and %d requests, and two jobs had the old limit", branches, len(pulls))
	}
	if old, now := calls("first-model"), calls("second-model"); old < 2 || now < 2 { // each call costs 1 USD
		t.Errorf("%d and %d calls, so no job spent more than the new limit", old, now)
	}
	log := record()
	for _, want := range []string{`"config.changed"`, `"config.used"`, `"usd_per_run":1.5`, `"usd_per_run":"none"`, "second-model", "local:"} {
		if !strings.Contains(log, want) {
			t.Error("the log lacks", want)
		}
	}
	if strings.Contains(log+out.String(), fakeKey) {
		t.Error("a key is in the log or in the output")
	}
}
