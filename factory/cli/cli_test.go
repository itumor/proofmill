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
	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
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

// People write the flag behind the command, as in every other program, and the docs do too.
// The guide says how to write the config, so it cannot need one.
func TestTheGuideNeedsNoConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := run(t.Context(), []string{"kit", "guide"}, nil); err != nil {
		t.Error(err)
	}
	if err := run(t.Context(), []string{"kit", "contract", "plan"}, nil); err == nil {
		t.Error("control: the other commands need one")
	}
}

func TestRevertedNamesTheJob(t *testing.T) {
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append("a", "job.review", "factory-shop-1", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string]string{"1": "did you mean factory-shop-1", "factory-shop-1": "no such request was opened at level shadow or auto"} {
		if err := command.All["reverted"].Run(t.Context(), command.Env{Config: &config.Config{}, Data: data, Actor: "a"}, []string{job}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", job, want, err)
		}
	}
}

func TestFlagsBehindTheCommand(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	// No variable holds the tokens, so a doctor that is not offline must fail.
	if err := run(t.Context(), []string{"--config", file, "doctor", "--offline"}, nil); err != nil {
		t.Error("doctor --offline:", err)
	}
	if err := run(t.Context(), []string{"--config", file, "doctor"}, nil); err == nil {
		t.Error("control: doctor without a token says that all is well")
	}
	if err := run(t.Context(), []string{"--config", file, "doctor", "everything"}, nil); err == nil || !strings.Contains(err.Error(), "everything") {
		t.Error("a word that means nothing is ignored:", err)
	}
}
