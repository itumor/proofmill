package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/sortie-ai/sortie/factory/all"
	"github.com/sortie-ai/sortie/factory/config"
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
		list := problems(t.Context(), load(t, configured(t, text)), true)
		if len(list) != 1 || !strings.Contains(list[0], c.want) {
			t.Errorf("%s: %q", c.name, list)
		}
	}
	models := `models:
  writer: { harness: codex, provider: openai, model: same, key: "env:PROOFMILL_TEST_FORGE" }
  reviewer: { harness: codex, provider: openai, model: same, key: "env:PROOFMILL_TEST_FORGE" }
`
	text := strings.Replace(sound, "  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }\n", "  sandbox: { on: true, provider: docker }\n  model_choice: { on: true, images: { codex: codex }, prices: { same: { input: 1, output: 1 } } }\n", 1) + models
	if list := problems(t.Context(), load(t, configured(t, text)), true); len(list) != 1 || !strings.Contains(list[0], "same model") {
		t.Errorf("reviewer with the model of the writer: %q", list)
	}
	text = strings.Replace(text, "model: same, key: \"env:PROOFMILL_TEST_FORGE\" }\n", "model: other, key: \"env:PROOFMILL_TEST_FORGE\" }\n", 1)
	if list := problems(t.Context(), load(t, configured(t, strings.Replace(text, "prices: { same", "prices: { other", 1))), true); len(list) != 1 || !strings.Contains(list[0], "The review has no model") {
		t.Errorf("reviewer without a price: %q", list)
	}
}

func load(t *testing.T, file string) *config.Config {
	t.Helper()
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
