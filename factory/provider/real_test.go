package provider

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/waittest"
)

// These tests hold what a real program or a real repo does, and what the tidy ones in the other
// tests do not.

var smallPlan = contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/b", Files: []string{"a.txt"}}},
	AcceptanceChecks: []contract.Check{{Name: "n", Command: "sh test.sh"}}}

// job answers start and status, and copies what it gets with start to the file "in".
func answers(status string) string {
	return `in=$(cat); case "$1" in start) printf %s "$in" > in; cp "$(printf %s "$in" | sed -n 's/.*"source_archive":"\([^"]*\)".*/\1/p')" source.tar 2>/dev/null
echo '{"output":{"handle":"h"}}';; status) echo '{"output":` + status + `}';; cancel) echo '{"output":{"state":"cancelled"}}';; esac`
}

func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-qm", "base"}} {
		if _, err := patch.Git(t.Context(), dir, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A repo can leave its tests out of an archive, and a patch can rewrite them.
func TestAnExternalCheckGetsTheWholeBase(t *testing.T) {
	p, dir := parse(t, answers(`{"state":"succeeded","evidence":[{"name":"n","result":"passed","summary":"s"}]}`), nil)
	os.MkdirAll(filepath.Join(dir, "packs/acme"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, "packs/acme/pack.yaml"), []byte("name: acme\nrestore: [proofs/]\nconfig: [acme.toml]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clone := repoWith(t, map[string]string{".gitattributes": "tests/ export-ignore\nv export-subst\n", "tests/a": "x\n", "v": "$Format:%H$\n"})
	in := ports.CheckIn{Clone: clone, Plan: smallPlan, Patch: []byte("p"), Packs: []string{"./packs/acme"}}
	if _, _, err := (tests{p, ports.Env{Config: &config.Config{Dir: dir}, Settings: map[string]any{"restore_paths": []any{"mine/"}}}}).Check(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Input struct {
			Restore []string `json:"restore_paths"`
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "in"))
	if err := json.Unmarshal(b, &sent); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mine/", "proofs/", "acme.toml", "test.sh"} {
		if !slices.Contains(sent.Input.Restore, want) {
			t.Errorf("the program does not learn that %s comes from the base: %q", want, sent.Input.Restore)
		}
	}
	files := map[string]string{}
	f, err := os.Open(filepath.Join(dir, "source.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for r := tar.NewReader(f); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		text, _ := io.ReadAll(r)
		files[h.Name] = string(text)
	}
	if files["tests/a"] != "x\n" || files["v"] != "$Format:%H$\n" {
		t.Errorf("the archive is not the base: %v", files)
	}
}

// start may leave its work running in the background. That work holds standard error open.
func TestWorkInTheBackgroundIsNoFailure(t *testing.T) {
	var out struct{ State string }
	err := Call(t.Context(), script(t, `sleep 8 >&2 & echo '{"output":{"state":"running"}}'`), "sandbox", "status", "k", 20*time.Second, map[string]string{"handle": "h"}, &out)
	if err != nil || out.State != "running" {
		t.Errorf("%+v %v", out, err)
	}
}

func TestExitCode10NamesTheProgram(t *testing.T) {
	err := Call(t.Context(), script(t, "echo the server is away >&2; exit 10"), "sandbox", "status", "k", 5*time.Second, map[string]string{"handle": "h"}, nil)
	if !errors.Is(err, ErrRetry) || !strings.Contains(err.Error(), "the server is away") || !strings.Contains(err.Error(), "sandbox") && !strings.Contains(err.Error(), "status") {
		t.Error(err)
	}
}

func TestTheReviewerIsAnotherModel(t *testing.T) {
	for reviewer, want := range map[string]string{"anthropic/claude-x": "failed", "claude-x": "failed", "Claude-X": "failed", "bedrock/claude-x": "failed", "": "failed", "openai/gpt-x": "passed"} {
		p, _ := parse(t, answers(`{"state":"succeeded","verdict":"approve","model":"`+reviewer+`","findings":[],"usage":{"input_tokens":1,"output_tokens":1,"usd":0,"measured":true}}`), nil)
		ev, _, err := review{p, "reviewer"}.Check(t.Context(), ports.CheckIn{Ticket: contract.Ticket{Key: "K-1", Title: "t", Body: "b", Author: "a", URL: "u"}, Patch: []byte("p"), WriterModel: "anthropic/claude-x"})
		if reviewer == "" && err != nil {
			continue // the contract refuses it
		}
		if err != nil || len(ev) != 1 || ev[0].Result != want {
			t.Errorf("%q: %+v %v", reviewer, ev, err)
		}
	}
}

// A long error is cut. The cut must not go through a secret, because half of one is not recognized.
func TestACutErrorShowsNoPartOfASecret(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_LONG", "fake-"+strings.Repeat("s3cr3t", 700))
	p, _ := parse(t, `echo "$LONG" >&2; echo the reason >&2; exit 1`, map[string]any{"env": map[string]any{"LONG": "env:PROOFMILL_TEST_LONG"}})
	err := p.Call(t.Context(), "gates", "authorize", "", map[string]any{"actor": "a", "role": "operator", "action": "start"}, nil)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") || !strings.Contains(err.Error(), "the reason") {
		t.Errorf("%.200v", err)
	}
}

func TestAPlanInTheTicketIsUsedAsItIs(t *testing.T) {
	p, dir := parse(t, answers(`{"state":"failed","error":"nobody should ask"}`), nil)
	got, _, err := planner{p, "planner"}.Plan(t.Context(), ports.PlanIn{Given: &smallPlan, Repos: []string{"a/b"}})
	if err != nil || got.Scope != smallPlan.Scope {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "in")); err == nil {
		t.Error("the program was asked although a person wrote the plan")
	}
}

func TestAnEditOfATicketArrives(t *testing.T) {
	event := func(key, body string) string {
		return `{"output":{"cursor":"c","events":[{"source_id":"77","kind":"issue","ticket":{"key":"` + key + `","title":"t","body":"` + body + `","author":"a","url":"u"}}]}}`
	}
	p, dir := parse(t, `cat answer`, nil)
	e := ports.Env{Data: dir, Config: &config.Config{}, Record: func(string, string, any) error { return nil }}
	e.Route.From.Connection = "tickets"
	poll := func(answer string) contract.Ticket {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "answer"), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
		x, err := newIntake(p, e)
		if err == nil {
			_, err = x.Workflow(dir)
		}
		if err != nil {
			t.Fatal(err)
		}
		return x.(*intake).state.Tickets["77"]
	}
	poll(event("K-1", "first"))
	if got := poll(event("K-1", "corrected")); got.Body != "corrected" {
		t.Errorf("the factory keeps the old text: %+v", got)
	}
	if got := poll(event("K-2", "another job")); got.Key != "K-1" {
		t.Errorf("one source id made a second job: %+v", got)
	}
}

// The limit of the built-in sandbox is ten minutes. Another factory gets the time that the config names.
func TestTheConfiguredTimeOfAnEngineCounts(t *testing.T) {
	run := func(settings map[string]any) (sent contract.Limits, err error) {
		p, dir := parse(t, `in=$(cat); case "$1" in start) printf %s "$in" > in; date +%s > began; echo '{"output":{"handle":"h"}}';;
status) if [ $(($(date +%s) - $(cat began))) -ge 3 ]; then echo '{"output":{"state":"succeeded","patch":""}}'; else echo '{"output":{"state":"running"}}'; fi;;
cancel) echo '{"output":{"state":"cancelled"}}';; esac`, settings)
		source := t.TempDir()
		_, err = Sandbox{p}.Run(t.Context(), ports.Run{Image: "x", Repo: "a/b", Source: source, Command: []string{"x"}, Plan: smallPlan, Limits: contract.Limits{CPU: 1, MemoryMB: 1, TimeoutS: 1}})
		b, _ := os.ReadFile(filepath.Join(dir, "in"))
		var doc struct {
			Input struct {
				Limits contract.Limits
				Repo   string
			}
		}
		if e := json.Unmarshal(b, &doc); e != nil {
			t.Fatal(e)
		}
		if doc.Input.Repo != "a/b" {
			t.Errorf("the program does not learn which repo it has: %s", b)
		}
		return doc.Input.Limits, err
	}
	if sent, err := run(map[string]any{"timeout_s": 60.0}); err != nil || sent.TimeoutS != 60 {
		t.Errorf("60 seconds in the config: %+v %v", sent, err)
	}
	if _, err := run(nil); err == nil {
		t.Error("control: without a setting the limit of the job counts")
	}
}

// What a person reads when the program is wrong has to say which program, and what to change.
func TestMessagesThatHelp(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_A", "fake-value-a")
	t.Setenv("PROOFMILL_TEST_B", "fake-value-b")
	ask := map[string]any{"actor": "a", "role": "operator", "action": "start"}
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"slow":      {"sleep 60", []string{"p.sh authorize", "did not end within 1s", "call_timeout_s"}},
		"busy":      {"exit 10", []string{"p.sh authorize", "exit code 10", "5 tries"}},
		"too much":  {`head -c 70000000 /dev/zero | tr '\0' x`, []string{"p.sh authorize", "more than 67108864 bytes"}},
		"a secret":  {`echo "{\"output\":{\"allow\":true,\"policy_version\":\"1\",\"reason\":\"$B\"}}"`, []string{"p.sh authorize", "secret B "}},
		"a mistake": {"echo no; exit 1", []string{"p.sh authorize", "exit status 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := parse(t, c.body, map[string]any{"call_timeout_s": 1.0, "env": map[string]any{"A": "env:PROOFMILL_TEST_A", "B": "env:PROOFMILL_TEST_B"}})
			if name != "slow" {
				p.Timeout = waittest.HangGuard
			}
			err := p.Call(t.Context(), "gates", "authorize", "k", ask, nil)
			for _, want := range c.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("want %q in: %.300v", want, err)
				}
			}
		})
	}
}

func TestKitTakesACommandAsTheConfigWritesIt(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"in.json": `{"actor":"a","role":"operator","action":"start"}`, "p.sh": `echo '{"output":{"allow":true,"policy_version":"1","reason":"fine"}}'`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	e := command.Env{Config: &config.Config{}}
	if err := kit(t.Context(), e, []string{"run", "gates", "authorize", "in.json", "exec:sh", "./p.sh"}); err != nil {
		t.Error(err)
	}
	if err := kit(t.Context(), e, []string{"run", "gates", "authorise", "in.json", "sh", "./p.sh"}); err == nil || !strings.Contains(err.Error(), "authorize") {
		t.Error("an unknown verb should list the verbs:", err)
	}
	if err := kit(t.Context(), e, []string{"run", "gate", "authorize", "in.json", "sh", "./p.sh"}); err == nil || !strings.Contains(err.Error(), "gates") {
		t.Error("an unknown port should list the ports:", err)
	}
}

func TestAPatchWithBinaryDataIsRefused(t *testing.T) {
	for body, bad := range map[string]bool{`a\u0000b`: true, `ab`: false} {
		p, dir := parse(t, `case "$1" in start) echo '{"output":{"handle":"h"}}';; status) cat status.json;; *) exit 2;; esac`, nil)
		os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"output":{"state":"succeeded","patch":"diff --git a/n.txt b/n.txt\nnew file mode 100644\n--- /dev/null\n+++ b/n.txt\n@@ -0,0 +1 @@\n+`+body+`\n"}}`), 0o600)
		source := t.TempDir()
		os.WriteFile(filepath.Join(source, "a.txt"), []byte("x\n"), 0o600)
		_, err := Sandbox{p}.Run(t.Context(), ports.Run{Image: "x", Repo: "a/b", Source: source, Result: t.TempDir(), Command: []string{"x"}, Plan: smallPlan, Limits: contract.Limits{CPU: 1, MemoryMB: 1, TimeoutS: 60}})
		if got := err != nil && strings.Contains(err.Error(), "binary data"); got != bad || !bad && err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// A command of the base such as "sh gate.sh" must not find a file of that name in the overlay.
func TestAProgramOfTheBaseRunsInItsFolder(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nconnections:\n  tickets: { type: file, path: tickets }\n  forge: { type: gitea, url: \"http://127.0.0.1:1\", token: \"env:X\" }\n" +
		"routes:\n  - from: { connection: tickets }\n    to: { connection: forge, repos: [team/shop] }\nfeatures:\n  gates: { on: true, provider: \"exec:sh gate.sh\" }\n"
	gate := func(allow string) string {
		return "cat > /dev/null; echo '{\"output\":{\"allow\":" + allow + ",\"policy_version\":\"1\",\"reason\":\"r\"}}'\n"
	}
	for name, text := range map[string]string{"base/factory.yaml": base, "base/gate.sh": gate("false"), "company/gate.sh": gate("true"),
		"company/factory.yaml": "version: 1\nextends: ../base/factory.yaml\n"} {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.Load(filepath.Join(dir, "company", "factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for command, allow := range map[string]bool{"exec:sh gate.sh": false, "exec:sh ./gate.sh": true} { // the second one is no program of the base
		p, err := New(ports.Env{Config: c, Name: command, Settings: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Allow bool }
		in := map[string]string{"actor": "a", "role": "operator", "action": "start"}
		if err := p.Call(t.Context(), "gates", "authorize", "k-"+command, in, &out); err != nil || out.Allow != allow {
			t.Errorf("%s: %v, %v", command, out.Allow, err)
		}
	}
}

func TestBytesThatAreNoTextAreRefused(t *testing.T) {
	if err := (Sandbox{}).fill(t.Context(), ports.Run{Source: t.TempDir(), Result: t.TempDir()}, "+caf\ufffd\n", filepath.Join(t.TempDir(), "x.tar")); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Error(err)
	}
}
