package run

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A whole job, from ticket to request, with a real harness, the model proxy and a model stub.
func TestJobWithHarness(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	proxyImage := image(t)
	net, _ := network(t)
	for name, c := range map[string]struct {
		harness string
		stub    string // one more variable of the model server
		limit   string // of the run
		day     string
		want    int
		why     string
	}{
		"opencode": {"opencode", "", "1000", "1000", 1, ""},
		"codex":    {"codex", "", "1000", "1000", 1, ""},
		// The same harness with a model that never stops asking. Only the limit ends the job.
		"spending limit": {"opencode", "STUB_LOOP=1", "60", "1000", 0, "limit"},
		"daily limit":    {"opencode", "STUB_LOOP=1", "1000", "20", 0, "usd_per_day"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harnessImage(t, c.harness)
			env := []string{"STUB_COMMAND=" + strings.ReplaceAll(fix, "times.sh", "times1.sh")}
			if c.stub != "" {
				env = append(env, c.stub)
			}
			server := stub(t, net, env...)
			repo := f.repo(t, 1)
			x := configured(t, f, f.url, repo, fmt.Sprintf("network: %s, proxy_image: %q", net, proxyImage),
				"  model_choice: { on: true, prices: { test-model: { input: 1000, output: 10 } } }\n",
				fmt.Sprintf(`models:
  writer: { harness: %s, provider: openai-compatible, model: test-model, url: "http://%s:8000/v1", key: %s }
limits: { repair_rounds: 0, usd_per_run: %s, usd_per_day: %s }
`, c.harness, server, "env:PROOFMILL_FAKE_MODEL_KEY", c.limit, c.day))
			if name == "daily limit" {
				x.slowRemove(t)
			}
			x.ticket(t, 1, ticket(1, "wrong result"))
			out, err := x.run(t)
			log := docker(t, "logs", server)
			calls := strings.Count(log, `"path"`)
			branches, pulls := f.seen(t, repo)
			t.Logf("%d calls: %s", calls, out)
			if len(branches) != c.want || len(pulls) != c.want || (err == nil) != (c.want == 1) {
				t.Errorf("%v and %d requests: %v\nmodel server: %s", branches, len(pulls), err, log)
			}
			if strings.Contains(log, `"key_ok":false`) || calls < 2 {
				t.Error("model server:", log)
			}
			if c.want == 1 {
				if got := f.file(t, repo, "proofmill/T-1", program(1)); !strings.Contains(got, "$1 * $2") {
					t.Errorf("branch holds %q", got)
				}
			} else if calls > 60 || c.day == "20" && calls > 23 || !strings.Contains(out, c.why) && !strings.Contains(out, "usd_per_run") { // each call costs 1 USD, and one for the title may be open at the end
				t.Errorf("%d calls with a limit of %s USD: %s", calls, c.limit, out)
			}
			if strings.Contains(out, fakeKey) {
				t.Error("the key is in the output of the router")
			}
		})
	}
}

// slowRemove gives the factory a Docker that needs a while to remove a worker, as on a busy machine. The
// worker goes on calling the model until then, many times a second.
func (x *factory) slowRemove(t testing.TB) {
	t.Helper()
	real, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(x.dir, "bin"), 0o700)
	if err := os.WriteFile(filepath.Join(x.dir, "bin", "docker"), []byte("#!/bin/sh\n[ \"$1\" != rm ] || sleep 3\nexec \""+real+"\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// Without the feature no worker can be chosen, so no job starts. The router says so.
func TestModelChoiceOff(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	repo := f.repo(t, 1)
	x := newFactory(t, f, f.url, repo, repair, "  model_choice: { on: false }\n", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	out, err := x.run(t)
	if _, pulls := f.seen(t, repo); err == nil || !strings.Contains(out, "model_choice is off") || len(pulls) != 0 {
		t.Errorf("%d requests, %v: %s", len(pulls), err, out)
	}
	x = newFactory(t, f, f.url, repo, repair, "  model_choice: { on: true }\n", "")
	x.ticket(t, 1, ticket(1, "wrong result"))
	if out, err := x.run(t); err != nil {
		t.Error(err, out)
	}
	if _, pulls := f.seen(t, repo); len(pulls) != 1 {
		t.Errorf("control: %d requests", len(pulls))
	}
}
