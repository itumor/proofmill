package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
	_ "github.com/sortie-ai/sortie/internal/tracker/file"
)

func load(t *testing.T, dir string) (*config.Config, string) {
	t.Helper()
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	file := filepath.Join(dir, "factory.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return c, file
}

// A run goes on without a missing folder and without refused files, so doctor has to name them.
func TestDoctorNamesTicketsThatNeverRun(t *testing.T) {
	dir := t.TempDir()
	c, _ := load(t, dir)
	env := ports.Env{Config: c, Route: c.Routes[1]}
	if err := reachTracker(t.Context(), env); err == nil || !strings.Contains(err.Error(), "tickets") {
		t.Error("a missing folder:", err)
	}
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	os.WriteFile(filepath.Join(dir, "tickets", "a.yaml"), []byte("{key: A, title: a, author: ann}"), 0o600)
	if err := reachTracker(t.Context(), env); err != nil {
		t.Error("a good ticket:", err)
	}
	os.WriteFile(filepath.Join(dir, "tickets", "b.yaml"), []byte("{key: B, title: b}"), 0o600)
	if err := reachTracker(t.Context(), env); err == nil || !strings.Contains(err.Error(), "b.yaml") || !strings.Contains(err.Error(), "author") {
		t.Error("a ticket without an author:", err)
	}
}

func TestFlagsAfterTheCommand(t *testing.T) {
	_, file := load(t, t.TempDir())
	for _, args := range [][]string{{"doctor", "-offline"}, {"run", "--unsafe"}, {"audit", "checkpoint", "--data", "x"}} {
		engine := func(context.Context, []string, io.Writer, io.Writer) int { t.Error("a job started"); return 0 }
		data := filepath.Join(t.TempDir(), "data")
		if err := run(t.Context(), append([]string{"--config", file, "--data", data}, args...), engine); err == nil || !strings.Contains(err.Error(), "before the command") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// The orchestrator would explain each failed ticket with its own limit of one session.
func TestNoCommentAboutTheOrchestrator(t *testing.T) {
	dir := t.TempDir()
	_, file := load(t, dir)
	os.Mkdir(filepath.Join(dir, "tickets"), 0o700)
	seen := false
	engine := func(_ context.Context, args []string, _, _ io.Writer) int {
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			t.Fatal(err)
		}
		var flow struct {
			Notifications []struct {
				Kind   string
				Events []string
			}
		}
		_, rest, _ := strings.Cut(string(b), "---\n")
		front, _, _ := strings.Cut(rest, "\n---\n")
		if err := json.Unmarshal([]byte(front), &flow); err != nil {
			t.Fatal(err)
		}
		// Without the entry the orchestrator comments by default.
		seen = len(flow.Notifications) == 1 && flow.Notifications[0].Kind == "tracker_comment" && len(flow.Notifications[0].Events) == 0
		return 0
	}
	_ = run(t.Context(), []string{"--config", file, "--data", filepath.Join(dir, "data"), "run"}, engine)
	if !seen {
		t.Error("the orchestrator comments on tickets")
	}
}
