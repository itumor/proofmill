package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
		if err := command.All["reverted"].Run(t.Context(), command.Env{Config: &config.Config{}, Data: data, Actor: "a", Role: "operator"}, []string{job}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", job, want, err)
		}
	}
}

func reverting(t *testing.T, gate, role string, flags ...string) (error, string) {
	t.Helper()
	dir := t.TempDir()
	c := &config.Config{Dir: dir, Routes: make([]config.Route, 1)}
	if gate != "" {
		c.Features = map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"on": true, "provider": gate}}}
	}
	data := filepath.Join(dir, "data")
	os.Mkdir(data, 0o700)
	log, err := audit.Open(audit.File(data))
	if err == nil {
		_, err = log.Append("a", "autonomy.opened", "shop-1", map[string]any{"repo": "a/b", "id": "1"})
	}
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "freeze.sh"), []byte("grep -q '\"action\":\"start\"' && a=false || a=true; echo '{\"output\":{\"allow\":'$a',\"policy_version\":\"1\",\"reason\":\"freeze\"}}'\n"), 0o600)
	err = command.All["reverted"].Run(t.Context(), command.Env{Config: c, Data: data, Actor: "a", Role: role}, append(flags, "shop-1"))
	b, _ := os.ReadFile(audit.File(data))
	return err, string(b)
}

// A practised revert is half of what unlocks a merge without a person, so not everybody may report one.
func TestRevertedAsksTheGates(t *testing.T) {
	for _, role := range []string{"viewer", "approver", "boss"} {
		if err, log := reverting(t, "", role); err == nil || strings.Contains(log, "autonomy.revert") {
			t.Errorf("%s: %v", role, err)
		}
	}
	if err, log := reverting(t, "exec:false", "operator"); err == nil || strings.Contains(log, "autonomy.revert") {
		t.Error("the external policy was not asked:", err)
	}
	// A freeze stops an exercise, but never the report that a merge was wrong.
	if err, log := reverting(t, "exec:sh ./freeze.sh", "operator", "--practised"); err == nil || !strings.Contains(err.Error(), "freeze") || strings.Contains(log, "autonomy.revert") {
		t.Error("an exercise in a freeze:", err)
	}
	if err, log := reverting(t, "exec:sh ./freeze.sh", "operator"); err != nil || !strings.Contains(log, "autonomy.revert") {
		t.Error("a real revert in a freeze:", err)
	}
	if err, log := reverting(t, "", "operator"); err != nil || !strings.Contains(log, "autonomy.revert") {
		t.Error("control:", err, log)
	}
}

// With a gate that cannot answer, every job is refused. Doctor has to say so before the first one.
func TestDoctorAsksTheGate(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "gate.sh"), []byte("cat > /dev/null; echo '{\"output\":{\"allow\":true,\"policy_version\":\"1\",\"reason\":\"fine\"}}'\n"), 0o600)
	for gate, bad := range map[string]bool{"exec:no-such-program": true, "exec:false": true, "exec:sh ./gate.sh": false, "builtin": false} {
		c := &config.Config{Dir: dir, Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"on": true, "provider": gate}}}}
		if got := live(t.Context(), c); (len(got) > 0) != bad {
			t.Errorf("%s: %q", gate, got)
		}
	}
}

// A memory without its repo stops every job, so doctor looks for the repo.
func TestDoctorLooksForTheLessons(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/repos/team/lessons") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"default_branch":"main","permissions":{"push":true}}`)
	}))
	defer s.Close()
	t.Setenv("PROOFMILL_TEST_X", "x")
	for repo, bad := range map[string]bool{"team/nope": true, "team/lessons": false} {
		r := config.Route{}
		r.To.Connection = "forge"
		c := &config.Config{Dir: t.TempDir(), Routes: []config.Route{r}, Connections: map[string]config.Connection{"forge": {Type: "gitea", URL: s.URL, Token: "env:PROOFMILL_TEST_X"}},
			Features: map[string]config.Feature{"memory": {On: true, Settings: map[string]any{"on": true, "repo": repo}}}}
		if got := strings.Join(live(t.Context(), c), "\n"); strings.Contains(got, "Feature memory cannot use the repo "+repo) != bad {
			t.Errorf("%s: %s", repo, got)
		}
	}
}

func TestExtraWordsAreRefused(t *testing.T) {
	for _, words := range [][]string{{"autonomy", "extra"}, {"after-merge", "shop-1", "nope"}} {
		err := command.All[words[0]].Run(t.Context(), command.Env{Config: &config.Config{}, Data: t.TempDir(), Actor: "a", Role: "operator"}, words[1:])
		if err == nil || !strings.Contains(err.Error(), words[len(words)-1]) {
			t.Errorf("%v: %v", words, err)
		}
	}
}

// People write the flag behind the command, as in every other program, and the docs do too.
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
