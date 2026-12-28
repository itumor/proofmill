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
