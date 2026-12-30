package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/itumor/proofmill/factory/all"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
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

// Ten jobs used up the 5000 calls that GitHub allows in an hour, because each look asks for every one of them.
func TestLooksStayBelowTheLimitOfGitHub(t *testing.T) {
	for _, jobs := range []int{1, 4, 5, 10, 15, 22, 1_000_000} {
		every := lookEvery(jobs)
		if every < 10*time.Second || every > time.Minute {
			t.Errorf("%d jobs: a look every %s", jobs, every)
		}
		if calls := float64(2+min(jobs, 24)) * time.Hour.Seconds() / every.Seconds(); calls > 2200 {
			t.Errorf("%d jobs: %.0f calls in an hour", jobs, calls)
		}
	}
	if lookEvery(4) != 10*time.Second {
		t.Error("the default number of jobs waits longer than before:", lookEvery(4))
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

// The usage list is long, so the last line must name the word that was wrong.
// With no command at all there is no word to name.
func TestUnknownCommandNamesTheCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"dcotor"}, `unknown command "dcotor"`},
		{nil, "unknown command"},
	} {
		err := run(t.Context(), tc.args, nil)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%v: got %v, want %q", tc.args, err, tc.want)
		}
	}
}
