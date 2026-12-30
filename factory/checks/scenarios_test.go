package checks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const login = ".proofmill/scenarios/login.sh"

// here runs the command of a check in its tree, without a container.
type here struct {
	mu   sync.Mutex // the state before and after the change run at the same time
	runs []string
}

func (h *here) Ready(context.Context, string) error { return nil }
func (h *here) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	command := r.Command[4] // sh -c wrap sh COMMAND ...
	h.mu.Lock()
	h.runs = append(h.runs, command)
	h.mu.Unlock()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = r.Source
	out, err := cmd.CombinedOutput()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return ports.Outcome{}, err
	}
	return ports.Outcome{ExitCode: cmd.ProcessState.ExitCode(), Log: string(out) + "\n" + r.Command[6] + " 0\n"}, nil // as the wrapper does
}

// repo is a base with a list of scenarios. The program says "no" in it.
func repo(list string, more map[string]string) map[string]string {
	files := map[string]string{
		"app.sh":                 "echo no\n",
		".proofmill/checks.yaml": "scenarios: [" + list + "]\n",
		login:                    "# secret source\ngot=$(sh app.sh)\necho \"the login says $got\"\n[ \"$got\" = yes ]\n",
	}
	for f, text := range more {
		files[f] = text
	}
	return files
}

// judge stages a change of base and gives the evidence of the tests check, and the commands that
// ran. The change always adds done.txt, which the only check of the plan asks for. An empty text
// deletes a file.
func judge(t *testing.T, settings map[string]any, base, change map[string]string) ([]contract.Evidence, []string) {
	t.Helper()
	dir := t.TempDir()
	put := func(files map[string]string) {
		for f, text := range files {
			f = filepath.Join(dir, f)
			if text == "" {
				if err := os.Remove(f); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(args ...string) {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	put(base)
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	put(map[string]string{"done.txt": "done\n"})
	put(change)
	run("add", "-A")

	c := &config.Config{Features: map[string]config.Feature{"tests": {On: true, Settings: settings}}}
	check, ok, err := ports.One[ports.Check](ports.Env{Config: c}, "tests")
	if err != nil || !ok {
		t.Fatal(err)
	}
	box := &here{}
	plan := contract.Plan{AcceptanceChecks: []contract.Check{{Name: "done", Command: "test -f done.txt"}}}
	out, _, err := check.Check(t.Context(), ports.CheckIn{Clone: dir, Image: "i", Sandbox: box, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	return out, box.runs
}

// line returns the evidence with this name, and there must be exactly one.
func line(t *testing.T, list []contract.Evidence, name string) contract.Evidence {
	t.Helper()
	var found []contract.Evidence
	for _, e := range list {
		if e.Name == name {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d lines %q in %+v", len(found), name, list)
	}
	return found[0]
}

var on = map[string]any{"scenarios": true}

func TestScenarioFails(t *testing.T) {
	// The one after it still runs, and its name is quoted.
	other := "e2e/it's $HOME.sh"
	out, _ := judge(t, on, repo(login+`, "`+other+`"`, map[string]string{other: "echo fine\n"}), nil)
	e := line(t, out, "scenario: "+login)
	if e.Result != "failed" || !strings.Contains(e.Log, "the login says no") {
		t.Errorf("%+v", e)
	}
	for _, e := range out {
		if strings.Contains(e.Summary+e.Log, "secret source") {
			t.Errorf("the source is in the evidence: %+v", e)
		}
	}
	if e := line(t, out, "scenario: "+other); e.Result != "passed" || e.Log != "fine" {
		t.Errorf("%+v", e)
	}
}

func TestScenarioPasses(t *testing.T) {
	// It fails in the base, so it passes only when it sees the change.
	out, runs := judge(t, on, repo(login, nil), map[string]string{"app.sh": "echo yes\n"})
	if e := line(t, out, "scenario: "+login); e.Result != "passed" || e.Log != "the login says yes" {
		t.Errorf("%+v", e)
	}
	if last := out[len(out)-1]; last.Name != "scenario: "+login || runs[len(runs)-1] != "sh '"+login+"'" {
		t.Errorf("the scenario is not the last: %+v, %q", out, runs)
	}
}

// refusedEarly wants the scenario to be the only line, and nothing to run.
func refusedEarly(t *testing.T, name, why string, out []contract.Evidence, runs []string) {
	t.Helper()
	if e := line(t, out, "scenario: "+name); e.Result != "failed" || !strings.Contains(e.Summary, why) {
		t.Errorf("%+v", e)
	}
	if len(out) != 1 || len(runs) != 0 {
		t.Errorf("something else ran: %+v, %q", out, runs)
	}
}

func TestScenarioEdited(t *testing.T) {
	for _, name := range []string{login, "e2e/login.sh"} { // also outside .proofmill/
		base := repo(name, map[string]string{name: "sh app.sh\n"})
		out, runs := judge(t, on, base, map[string]string{name: "true\n"})
		refusedEarly(t, name, "edits", out, runs)
	}
	// A list that the change empties is still that of the base.
	out, runs := judge(t, on, repo(login, nil), map[string]string{login: "true\n", ".proofmill/checks.yaml": "scenarios: []\n"})
	refusedEarly(t, login, "edits", out, runs)
}

func TestScenarioDeleted(t *testing.T) {
	base := repo(login, nil)
	out, runs := judge(t, on, base, map[string]string{login: ""})
	refusedEarly(t, login, "deletes", out, runs)
	out, runs = judge(t, on, base, map[string]string{login: "", "other.sh": base[login]})
	refusedEarly(t, login, "moves", out, runs)
}

func TestScenarioNotInBase(t *testing.T) {
	// A file that the change brings is not one that a person merged.
	out, runs := judge(t, on, repo("new.sh", nil), map[string]string{"new.sh": "true\n"})
	refusedEarly(t, "new.sh", "no regular file", out, runs)
	out, runs = judge(t, on, repo(".proofmill/scenarios", nil), nil)
	refusedEarly(t, ".proofmill/scenarios", "no regular file", out, runs)
}

func TestScenarioOff(t *testing.T) {
	for name, settings := range map[string]map[string]any{"not set": nil, "false": {"scenarios": false}} {
		out, runs := judge(t, settings, repo(login+", other.sh", nil), nil)
		for _, f := range []string{login, "other.sh"} {
			if e := line(t, out, "scenario: "+f); e.Result != "skipped" || e.Summary != "scenarios are off in the settings" || e.Log != "" {
				t.Errorf("%s: %+v", name, e)
			}
		}
		if strings.Contains(strings.Join(runs, "\n"), login) {
			t.Errorf("%s: a scenario ran: %q", name, runs)
		}
	}
}

func TestScenarioNoList(t *testing.T) {
	base := repo("", nil)
	delete(base, ".proofmill/checks.yaml")
	for _, settings := range []map[string]any{nil, on} {
		if out, _ := judge(t, settings, base, nil); len(out) != 1 || out[0].Name != "plan: done" || out[0].Result != "passed" {
			t.Errorf("%+v", out)
		}
	}
}
