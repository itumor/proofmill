package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// plot is a forge with one repo in a folder, and a sandbox that really runs a command there.
type plot struct {
	ports.Forge
	ports.Sandbox
	repo   string
	silent bool
}

func (*plot) Base(context.Context, string) (string, error) { return "main", nil }
func (p *plot) Remote(string) (string, []string, []string) { return p.repo, nil, nil }
func (*plot) Find(context.Context, string, string, string) (ports.Request, error) {
	return ports.Request{}, ports.ErrNotFound
}
func (*plot) Ready(context.Context, string) error { return nil }
func (p *plot) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	if p.silent {
		return ports.Outcome{}, errors.New("the sandbox does not answer")
	}
	c := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	c.Dir = r.Source
	out, err := c.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: c.ProcessState.ExitCode(), Log: string(out)}, nil
}

func TestDoctorNamesAPackWithoutTests(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_FORGE", "not-a-real-value")
	dir := t.TempDir()
	here := &plot{repo: filepath.Join(dir, "repo")}
	ports.Register("request", "plot", func(ports.Env) (ports.Forge, error) { return here, nil })
	ports.Register("sandbox", "plot", func(ports.Env) (ports.Sandbox, error) { return here, nil })
	put := func(name, text string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		t.Helper()
		for _, args := range [][]string{{"init", "--quiet", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "--quiet", "-m", "one"}} {
			c := exec.Command("git", args...)
			c.Dir = here.repo
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("git %q: %v %s", args, err, out)
			}
		}
	}
	put("tickets/a.yaml", "{key: A, title: a, author: ann}")
	put("shell/pack.yaml", `name: shell
restore: ["*.test.sh"]
tests:
  - name: shell test
    run: 'for f in *.test.sh; do [ ! -e "$f" ] || { sh "$f" && echo "ok $f"; }; done'
    passed: '^ok '
    files: ["*.sh"]
`)
	put("repo/app.sh", "echo yes\n")
	commit()
	load := func(more string) *config.Config {
		t.Helper()
		put("factory.yaml", `version: 1
connections:
  tickets: { type: file, path: ./tickets }
  forge: { type: gitea, url: "http://127.0.0.1:1", token: "env:PROOFMILL_TEST_FORGE" }
routes:
  - from: { connection: tickets }
    to: { connection: forge, repos: [a/app] }
    pack: [./shell]
`+more+`features:
  request: { on: true, provider: plot }
  sandbox: { on: true, provider: plot, image: alpine, command: [sh, work.sh] }
`)
		c, err := config.Load(filepath.Join(dir, "factory.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	data := filepath.Join(dir, "data")
	says := func(c *config.Config, offline bool) string {
		t.Helper()
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		was := os.Stdout
		os.Stdout = out
		defer func() { os.Stdout = was }()
		err = doctor(t.Context(), c, data, offline)
		text, _ := os.ReadFile(out.Name())
		if err != nil || !strings.Contains(string(text), "no problems found") {
			t.Errorf("a missing test is a note and no problem: %v\n%s", err, text)
		}
		return string(text)
	}
	has := func(text string, want ...string) {
		t.Helper()
		for _, w := range want {
			if strings.Count(text, w) != 1 {
				t.Errorf("not once %q:\n%s", w, text)
			}
		}
	}
	const none, unknown = "note: Route 1: the pack shell finds no test on the main branch of a/app, so no request there merges by itself until one is there.", "it is not known yet whether a test is on the main branch of a/app for: shell."
	c := load("")
	has(says(c, false), none, "one small setup request")
	has(says(c, true), unknown)
	here.silent = true
	has(says(c, false), unknown)
	here.silent = false
	has(says(load("    baseline_test: false\n"), false), none, "is off with baseline_test: false")
	if _, err := os.Stat(filepath.Join(data, "audit.jsonl")); err == nil {
		t.Error("doctor writes to the log")
	}
	put("repo/app.test.sh", "[ \"$(sh app.sh)\" = yes ]\n")
	commit()
	if text := says(c, false); strings.Contains(text, "main branch of a/app") {
		t.Errorf("there is a test now:\n%s", text)
	}
}
