package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/sortie-ai/sortie/factory/all"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
)

const text = `version: 1
connections:
  down: { type: jira, flavor: cloud, url: "http://127.0.0.1:1", path: KAN, token: "file:SECRET-that-is-missing" }
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: down }
    to: { connection: forge, repos: [a/one] }
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/two] }
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`

func TestOneBadRouteDoesNotStopTheOthers(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	started := 0
	engine := func(context.Context, []string, io.Writer, io.Writer) int { started++; return 0 }
	err := run(context.Background(), []string{"--config", file, "--data", filepath.Join(dir, "data"), "run"}, engine)
	if started != 1 || err == nil || !strings.Contains(err.Error(), "route 1:") || strings.Contains(err.Error(), "route 2:") {
		t.Errorf("%d routes started: %v", started, err)
	}
}

func TestARouteWithoutWorkEnds(t *testing.T) {
	old := idle
	idle = 200 * time.Millisecond
	defer func() { idle = old }()
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := func(ctx context.Context, _ []string, _, _ io.Writer) int { <-ctx.Done(); return 0 }
	err := run(t.Context(), []string{"--config", file, "--data", filepath.Join(dir, "data"), "run"}, engine)
	if err == nil || !strings.Contains(err.Error(), "route 2: the tracker held tickets back") {
		t.Error(err)
	}
}

// A checkpoint of a log that is not there proves nothing, and a later check with a real one would
// report a fraud.
func TestCheckpointNeedsALog(t *testing.T) {
	data := t.TempDir()
	for _, args := range [][]string{{"audit", "checkpoint"}, {"--seq", "3", "--hash", "ab", "audit", "verify"}} {
		err := run(t.Context(), append([]string{"--data", data}, args...), nil)
		if err == nil || !strings.Contains(err.Error(), "--data") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if list, _ := os.ReadDir(data); len(list) != 0 {
		t.Error("a question made a file:", list)
	}
}

// A killed run leaves containers behind. The next run removes them, also when the route was changed
// since then or has no ticket.
func TestLeftoversOfAnotherRoute(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\necho \"$*\" >> '"+calls+"'\ncase $1 in ps) echo left;; esac\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file, old := filepath.Join(dir, "factory.yaml"), filepath.Join(dir, "data", "route-old")
	os.WriteFile(file, []byte(text), 0o600)
	os.MkdirAll(old, 0o700)
	os.WriteFile(filepath.Join(old, "sandbox.owner"), []byte("0123456789abcdef"), 0o600)
	run(t.Context(), []string{"--config", file, "--data", filepath.Join(dir, "data"), "run"}, func(context.Context, []string, io.Writer, io.Writer) int { return 0 })
	if b, _ := os.ReadFile(calls); !strings.Contains(string(b), "label=proofmill.owner=0123456789abcdef") || !strings.Contains(string(b), "rm -f left") {
		t.Errorf("the old container stays: %s", b)
	}
}

// The review refuses the writer's own model. Without this check a job finds out when all work is paid.
func TestDoctorComparesTheModels(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\necho 29.0.0\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file := filepath.Join(dir, "factory.yaml")
	for reviewer, bad := range map[string]bool{"small": true, "other": false} {
		models := "models:\n"
		for role, name := range map[string]string{"writer": "small", "reviewer": reviewer} {
			models += "  " + role + ": { harness: opencode, provider: openai-compatible, url: \"http://127.0.0.1:1/v1\", model: " + name + " }\n"
		}
		os.WriteFile(file, []byte(strings.Replace(text, "image: alpine, command: [sh, work.sh]", "network: bridge", 1)+models), 0o600)
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(live(t.Context(), c), "\n")
		if strings.Contains(got, "same model as the writer") != bad {
			t.Errorf("reviewer %s: %s", reviewer, got)
		}
	}
}

type quiet struct{ ports.Intake }

func (quiet) Workflow(string) (map[string]any, error) { return map[string]any{}, nil }

// The orchestrator looks for work every 30 seconds by itself, so one job more than limits.parallel
// waited half a minute for a place that was free.
func TestAFreePlaceIsFilledSoon(t *testing.T) {
	flow, err := workflow(&config.Config{}, quiet{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(flow)
	var front struct {
		Polling struct {
			IntervalMS int `json:"interval_ms"`
		}
	}
	if err := json.Unmarshal([]byte(strings.Split(string(b), "---\n")[1]), &front); err != nil {
		t.Fatal(err)
	}
	if ms := front.Polling.IntervalMS; ms < 5_000 || ms > 10_000 { // more often would use up the calls of a tracker
		t.Error("milliseconds between two looks:", ms)
	}
}
