package run

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

const fakeKey = "sk-" + "FAKE-never-a-real-key-0123456789"

const fix = `sed -i 's/+/*/' times.sh`

// harnesses are the programs under test. Both are open source and need no account.
var harnesses = map[string]string{"opencode": "proofmill-opencode:1.19.6", "codex": "proofmill-codex:0.180.0"}

// harnessImage builds the image of a harness from deploy/harness, once.
func harnessImage(t testing.TB, name string) string {
	t.Helper()
	full := harnesses[name]
	if exec.Command("docker", "image", "inspect", full).Run() != nil {
		docker(t, "build", "-q", "--label", label, "-f", "../../deploy/harness/"+name+".Dockerfile", "-t", full, "../../deploy/harness")
	}
	return full
}

// stubImage holds the model server of the tests.
func stubImage(t testing.TB) string {
	t.Helper()
	const name = "proofmill-run-stub:test"
	stubbed.Do(func() {
		dir, err := os.MkdirTemp("", "proofmill-stub-")
		if err != nil {
			stubErr = err.Error()
			return
		}
		defer os.RemoveAll(dir)
		os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+worker+"\nCOPY stub /stub\nEXPOSE 8000\nUSER 65532\nENTRYPOINT [\"/stub\"]\n"), 0o600)
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "stub"), "./stub")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+docker(t, "version", "-f", "{{.Server.Arch}}"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			out, err = exec.Command("docker", "build", "-q", "--label", label, "-t", name, dir).CombinedOutput()
		}
		if err != nil {
			stubErr = string(out)
		}
	})
	if stubErr != "" {
		t.Fatal(stubErr)
	}
	return name
}

// stub starts a model server and returns its name in the network.
func stub(t testing.TB, network string, env ...string) string {
	t.Helper()
	name := "proofmill-run-stub-" + random()
	args := []string{"run", "-d", "--name", name, "--label", label, "--network", network, "-e", "STUB_KEY=" + fakeKey, "-e", "STUB_COMMAND=" + fix}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	docker(t, append(args, stubImage(t))...)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	return name
}

func sources(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "times.sh"), []byte("#!/bin/sh\necho $(($1 + $2))\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "test.sh"), []byte("#!/bin/sh\n[ \"$(sh times.sh 3 4)\" = 12 ]\n"), 0o644)
	return dir
}

// metered is the context that the router gives to a sandbox.
func metered(t *testing.T, run, day float64) (context.Context, func()) {
	t.Helper()
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return audit.Watch(t.Context(), log, "test", "J", run, day)
}

// The limits hold for each call, not for each stage. The control is TestHarness, where the same
// job needs at least two calls and ends well.
func TestALimitStopsAHarnessBetweenTwoCalls(t *testing.T) {
	t.Parallel()
	proxyImage := image(t)
	net, _ := network(t)
	harnessImage(t, "opencode")
	for name, c := range map[string]struct {
		run, day float64
		want     string
	}{
		"day":      {1, .001, "usd_per_day"},
		"run":      {.001, 1, "usd_per_run"},
		"no meter": {0, 0, "no meter"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := stub(t, net)
			conf := &config.Config{Models: map[string]config.Model{"writer": {Harness: "opencode", Provider: "openai-compatible", Model: "test-model",
				Key: "env:PROOFMILL_FAKE_MODEL_KEY", URL: "http://" + server + ":8000/v1"}}, Features: map[string]config.Feature{"model_choice": {On: true,
				Settings: map[string]any{"prices": map[string]any{"test-model": map[string]any{"input": 1, "output": 10}}}}}}
			s := provider(t, "docker", conf, map[string]any{"network": net, "proxy_image": proxyImage})
			models, _, err := ports.One[ports.Models](ports.Env{Config: conf}, "model_choice")
			if err != nil {
				t.Fatal(err)
			}
			w, err := models.Worker("writer")
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if c.run > 0 {
				var done func()
				ctx, done = metered(t, c.run, c.day)
				defer done()
			}
			limits := small // its own limit is 1 USD, so only the meter can stop the job
			limits.MemoryMB = 1024
			_, err = s.Run(ctx, ports.Run{Image: w.Image, Source: sources(t), Command: w.Command, Limits: limits, Role: "writer", Result: t.TempDir()})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
			// A harness may have a second call open at the same time, for the title of its session.
			if log := docker(t, "logs", server); strings.Count(log, `"path"`) > 2 {
				t.Error("the job went on:", log)
			}
		})
	}
}

func TestHarness(t *testing.T) {
	t.Parallel()
	proxyImage := image(t)
	net, _ := network(t)
	for name, m := range map[string]config.Model{
		"opencode, chat":      {Harness: "opencode", Provider: "openai-compatible"},
		"opencode, anthropic": {Harness: "opencode", Provider: "anthropic"},
		"opencode, openai":    {Harness: "opencode", Provider: "openai"},
		"codex, responses":    {Harness: "codex", Provider: "openai-compatible"},
		// Codex knows this name and works in another way with it, so the image needs more than for test-model.
		"codex, openai": {Harness: "codex", Provider: "openai", Model: "gpt-6.2-sol"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harnessImage(t, m.Harness)
			server := stub(t, net)
			if m.Model == "" {
				m.Model = "test-model"
			}
			m.Key, m.URL = "env:PROOFMILL_FAKE_MODEL_KEY", "http://"+server+":8000/v1"
			if m.Provider == "anthropic" {
				m.URL = "http://" + server + ":8000"
			}
			c := &config.Config{Models: map[string]config.Model{"writer": m}, Features: map[string]config.Feature{"model_choice": {On: true,
				Settings: map[string]any{"prices": map[string]any{m.Model: map[string]any{"input": 1, "output": 10}}}}}}
			s := provider(t, "docker", c, map[string]any{"network": net, "proxy_image": proxyImage})
			models, _, err := ports.One[ports.Models](ports.Env{Config: c}, "model_choice")
			if err != nil {
				t.Fatal(err)
			}
			w, err := models.Worker("writer")
			if err != nil {
				t.Fatal(err)
			}
			limits := small
			limits.MemoryMB = 1024
			result := t.TempDir()
			ctx, done := metered(t, 1, 1)
			defer done()
			o, err := s.Run(ctx, ports.Run{Image: w.Image, Source: sources(t), Command: w.Command, Limits: limits, Role: "writer", Result: result})
			log := docker(t, "logs", server)
			if err != nil || o.ExitCode != 0 {
				t.Fatalf("%v, exit code %d\n%s\nmodel server: %s", err, o.ExitCode, o.Log, log)
			}
			if b, _ := os.ReadFile(filepath.Join(result, "times.sh")); !strings.Contains(string(b), "$1 * $2") {
				t.Errorf("the program is not repaired: %s\n%s\nmodel server: %s", b, o.Log, log)
			}
			calls := int64(strings.Count(log, `"path"`))
			if strings.Contains(log, `"key_ok":false`) || strings.Count(log, `"model":"`+m.Model+`"`) != int(calls) || calls < 2 {
				t.Error("model server:", log)
			}
			if u := o.Usage; !u.Measured || u.InputTokens != 1000*calls || u.OutputTokens != 100*calls || u.USD < 0.0019*float64(calls) || u.USD > 0.0021*float64(calls) {
				t.Errorf("usage %+v after %d calls", u, calls)
			}
			t.Logf("%d calls, usage %+v", calls, o.Usage)
		})
	}
}
