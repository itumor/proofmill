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
	"github.com/sortie-ai/sortie/factory/audit"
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
		got := strings.Join(problems(t.Context(), c, t.TempDir(), false), "\n")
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

const sound = `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/two] }
    pack: [go]
features:
  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }
`

func configured(t *testing.T, text string) string {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// A flag means the same before and after the command, and a word that nobody reads is an error.
func TestFlagsAfterTheCommand(t *testing.T) {
	file := configured(t, sound)
	for _, args := range [][]string{{"--config", file, "--offline", "doctor"}, {"doctor", "--offline", "--config", file}} {
		if err := run(t.Context(), args, nil); err != nil {
			t.Errorf("%v: %v", args, err) // without --offline the forge does not answer
		}
	}
	for _, args := range [][]string{{"--config", file, "--offline", "doctor", "now"}, {"--config", file, "run", "twice"}} {
		if err := run(t.Context(), args, nil); err == nil || !strings.Contains(err.Error(), args[len(args)-1]) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// doctor names what would stop every job, also without a network.
func TestDoctorFindsWhatNoJobSurvives(t *testing.T) {
	for _, c := range []struct{ name, old, new, want string }{
		{"no such pack", "pack: [go]", "pack: [nosuch]", `no pack "nosuch"`},
		{"folder without ./", "pack: [go]", "pack: [packs/company]", "a folder starts with ./"},
		{"no plan step", "features:\n", "features:\n  plan: { on: false }\n", "feature plan is off"},
		{"reviewer without a model", "features:\n", "features:\n  review_agent: { on: true, model: ghost }\n", "ghost"},
	} {
		text := strings.Replace(sound, c.old, c.new, 1)
		list := problems(t.Context(), loaded(t, configured(t, text)), t.TempDir(), true)
		if len(list) != 1 || !strings.Contains(list[0], c.want) {
			t.Errorf("%s: %q", c.name, list)
		}
	}
	models := `models:
  writer: { harness: codex, provider: openai, model: same, key: "env:PROOFMILL_TEST_FORGE" }
  reviewer: { harness: codex, provider: openai, model: same, key: "env:PROOFMILL_TEST_FORGE" }
`
	text := strings.Replace(sound, "  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }\n", "  sandbox: { on: true, provider: docker }\n  model_choice: { on: true, images: { codex: codex }, prices: { same: { input: 1, output: 1 } } }\n", 1) + models
	if list := problems(t.Context(), loaded(t, configured(t, text)), t.TempDir(), true); len(list) != 1 || !strings.Contains(list[0], "same model") {
		t.Errorf("reviewer with the model of the writer: %q", list)
	}
	text = strings.Replace(text, "model: same, key: \"env:PROOFMILL_TEST_FORGE\" }\n", "model: other, key: \"env:PROOFMILL_TEST_FORGE\" }\n", 1)
	if list := problems(t.Context(), loaded(t, configured(t, strings.Replace(text, "prices: { same", "prices: { other", 1))), t.TempDir(), true); len(list) != 1 || !strings.Contains(list[0], "The review has no model") {
		t.Errorf("reviewer without a price: %q", list)
	}
}

func loaded(t *testing.T, file string) *config.Config {
	t.Helper()
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Checkpoint prints "--seq N --hash H", and people paste that behind the command.
func TestAuditFlagsMayStandBehindTheCommand(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	r, err := log.Append("a", "x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"--data", data, "--seq", "1", "--hash", r.Hash, "audit", "verify"}, true},
		{[]string{"--data", data, "audit", "verify", "--seq", "1", "--hash", r.Hash}, true},
		{[]string{"audit", "verify", "--data", data, "--seq", "1", "--hash", r.Hash}, true},
		{[]string{"--data", data, "audit", "verify", "--seq", "1", "--hash", "wrong"}, false},
		{[]string{"--data", data, "audit", "verify", "--seq", "2", "--hash", r.Hash}, false},
		{[]string{"--data", data, "audit", "verify"}, false},
		{[]string{"--data", data, "audit", "verify", "--seq", "1", "--hash", r.Hash, "more"}, false},
	} {
		if err := run(t.Context(), c.args, nil); (err == nil) != c.ok {
			t.Errorf("%q: %v", c.args, err)
		}
	}
}

// A run refuses a policy file that changed without a new version, so doctor must name it.
func TestDoctorSeesThePolicyThatARunRefuses(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	file, policy, data := filepath.Join(dir, "factory.yaml"), filepath.Join(dir, "policy.yaml"), filepath.Join(dir, "data")
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	doctor := func() error {
		return run(t.Context(), []string{"--config", file, "--data", data, "--offline", "doctor"}, nil)
	}
	write(file, text+"  gates: { on: true, policy: policy.yaml }\n")
	write(policy, "version: 1\n")
	if err := doctor(); err != nil {
		t.Fatal("control, before the first run:", err)
	}
	if _, err := os.Stat(data); err == nil {
		t.Error("doctor made a data folder")
	}
	run(t.Context(), []string{"--config", file, "--data", data, "run"}, func(context.Context, []string, io.Writer, io.Writer) int { return 0 })
	if err := doctor(); err != nil {
		t.Fatal("control, after a run:", err)
	}
	write(policy, "version: 1\nplan_approval: [all]\n")
	if doctor() == nil {
		t.Error("no problem found, but a run refuses this policy file")
	}
	write(policy, "version: 2\nplan_approval: [all]\n")
	if err := doctor(); err != nil {
		t.Error("control, with a new version:", err)
	}
	recs, _ := audit.Read(audit.File(data))
	if n := len(recs); n != 1 {
		t.Errorf("doctor wrote to the log: %d records", n)
	}
}

func TestDoctorNamesASwitchedOffSandbox(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	file := filepath.Join(t.TempDir(), "factory.yaml")
	if err := os.WriteFile(file, []byte(strings.Replace(text, "sandbox: { on: true", "sandbox: { on: false", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(live(t.Context(), c), " ")
	if strings.Contains(got, "nil") || !strings.Contains(got, "sandbox is off, and no job runs without it") {
		t.Error(got)
	}
}

// "run --config other.yaml" must not run the config of this folder, and a typo must not run at all.
func TestFlagsBehindACommandCount(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	t.Chdir(t.TempDir())
	os.WriteFile("other.yaml", []byte(text), 0o600)
	for _, cmd := range []string{"doctor", "run"} {
		err := run(t.Context(), []string{cmd, "--config", "missing.yaml"}, nil)
		if err == nil || !strings.Contains(err.Error(), "missing.yaml") {
			t.Errorf("%s with another config: %v", cmd, err)
		}
		if err := run(t.Context(), []string{"--config", "other.yaml", cmd, "now"}, nil); err == nil || !strings.Contains(err.Error(), `does not know "now"`) {
			t.Errorf("%s with an extra word: %v", cmd, err)
		}
	}
	if err := run(t.Context(), []string{"doctor", "--config", "other.yaml", "--offline"}, nil); err != nil {
		t.Error("control:", err)
	}
}
