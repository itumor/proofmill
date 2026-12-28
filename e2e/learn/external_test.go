package learn

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
)

// python is the interpreter itself. A version manager's shim would cost half a second for each call.
var python = sync.OnceValue(func() string {
	out, err := exec.Command("python3", "-c", "import sys; print(sys.executable)").Output()
	if err != nil {
		panic("the tests need python3: " + err.Error())
	}
	return strings.TrimSpace(string(out))
})

type call struct {
	Port, Verb, Key string
	Env, Home       []string
	Settings, Input map[string]any
}

// external is a job in which an outside program serves every port.
func external(t *testing.T, name string) (*job, string) {
	t.Helper()
	s, _ := start(t)
	repo := s.repo(t, name, app)
	all := []string{"intake", "plan", "scheduler", "tests", "review_agent", "deeper_checks", "after_merge", "memory", "gates", "audit"}
	more := ""
	for _, port := range all {
		more += "  " + port + ": { on: true, provider: 'exec:PYTHON ./all.py " + port + "', call_timeout_s: 20 }\n"
	}
	more = strings.Replace(more, "after_merge: { on: true,", "after_merge: { on: true, targets: { "+repo+": [ { kind: http, ref: 'http://127.0.0.1:9' } ] },", 1)
	more += "  request: { on: true, provider: 'exec:PYTHON ./all.py request', url: '" + s.url + "', env: { FORGE_TOKEN: 'env:PROOFMILL_E2E_GITEA' } }\n"
	more += "  model_choice: { on: true, provider: 'exec:PYTHON ./all.py model_choice', harness: { stub: { image: none, command: [sh, -c, \"" +
		"tr + '*' < times.sh > x && cat x > times.sh && rm x" + "\"] } } }\n"
	j := newJob(t, []string{repo}, ticket, fix, "", more)
	lines := strings.Split(readFile(t, j.dir+"/factory.yaml"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "  sandbox:") {
			lines[i] = "  sandbox: { on: true, provider: 'exec:PYTHON ./all.py sandbox' }"
		}
	}
	write(t, j.dir+"/factory.yaml", strings.ReplaceAll(strings.Join(lines, "\n"), "PYTHON", python()))
	write(t, j.dir+"/all.py", readFile(t, "testdata/all.py"))
	j.env = []string{"PROOFMILL_E2E_OTHER=must-stay-inside"}
	return j, repo
}

func (j *job) calls(t *testing.T) []call {
	t.Helper()
	var out []call
	for _, l := range strings.Split(strings.TrimSpace(readFile(t, j.dir+"/state/calls.jsonl")), "\n") {
		var c call
		if err := json.Unmarshal([]byte(l), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func TestEveryPortCanBeExternal(t *testing.T) {
	t.Parallel()
	j, repo := external(t, "external")
	j.must(t, "run")
	p := j.s.pulls(t, repo)
	if len(p) != 1 || p[0].Head.Ref != "proofmill/X-1" {
		t.Fatalf("%+v", p)
	}
	for _, want := range []string{"opened by the external program", "external unit test: passed", "external policy: passed", "review: passed"} {
		if !strings.Contains(p[0].Body, want) {
			t.Errorf("no %q in\n%s", want, p[0].Body)
		}
	}
	if !strings.Contains(j.s.file(t, repo, "times.sh", "proofmill/X-1"), "$1 * $2") {
		t.Error("the external patch is not on the branch")
	}
	j.must(t, "run") // the ticket is known, so no second request
	if n := len(j.s.pulls(t, repo)); n != 1 {
		t.Errorf("%d requests", n)
	}
	j.s.merge(t, repo, p[0], "merge")
	if out := j.must(t, "after-merge"); !strings.Contains(out, `"state":"healthy"`) {
		t.Error(out)
	}
	j.must(t, "audit-mirror")

	seen := map[string]bool{}
	for _, c := range j.calls(t) {
		seen[c.Port+"."+c.Verb] = true
		if len(c.Home) != 0 {
			t.Errorf("%s sees a home folder with %v", c.Port, c.Home)
		}
		env := slices.DeleteFunc(c.Env, func(n string) bool {
			return slices.Contains([]string{"PATH", "HOME", "LC_CTYPE", "__CF_USER_TEXT_ENCODING"}, n)
		})
		want := []string(nil)
		if c.Port == "request" {
			want = []string{"FORGE_TOKEN"}
		}
		if !slices.Equal(env, want) && len(env)+len(want) > 0 {
			t.Errorf("%s.%s sees %v, the config grants %v", c.Port, c.Verb, env, want)
		}
		if _, told := c.Settings["env"]; told {
			t.Errorf("%s got its env block as a setting", c.Port)
		}
	}
	for _, want := range []string{"intake.poll", "plan.start", "scheduler.acquire", "scheduler.release", "sandbox.start", "request.open", "tests.start",
		"review_agent.start", "deeper_checks.start", "after_merge.watch", "memory.recall", "gates.authorize", "audit.append", "model_choice.resolve"} {
		if !seen[want] {
			t.Errorf("%s was never called", want)
		}
	}

	// The copy of the audit log notices a rewritten original.
	log := readFile(t, j.dir+"/data/audit.jsonl")
	if n := strings.Count(readFile(t, j.dir+"/state/audit"), "\n"); n != strings.Count(log, "\n") {
		t.Errorf("%d records copied of %d", n, strings.Count(log, "\n"))
	}
	lines := strings.SplitAfter(log, "\n")
	os.WriteFile(j.dir+"/data/audit.jsonl", []byte(strings.Join(lines[:len(lines)-2], "")), 0o600)
	j.refused(t, "the local log was changed", "audit-mirror")
}

// Each port that says no, breaks its contract or fails must stop the job before it reaches the forge.
func TestAnExternalPortCanStopTheJob(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ broken, want string }{
		{"plan no", "no idea"}, {"scheduler no", "no lease server"}, {"sandbox no", "exit code"}, {"tests no", "refused: check"},
		{"review_agent no", "verdict reject"}, {"deeper_checks no", "gave no evidence"}, {"gates no", "external rule"},
		{"model_choice no", "unheard-of"}, {"memory no", "more than 4096 bytes"}, {"request no", "the forge is closed"}, {"intake no", ""},
		{"plan contract", "broke the contract"}, {"scheduler contract", "broke the contract"}, {"sandbox contract", "broke the contract"}, {"tests contract", "broke the contract"},
		{"review_agent contract", "broke the contract"}, {"deeper_checks contract", "broke the contract"}, {"gates contract", "broke the contract"},
		{"model_choice contract", "broke the contract"}, {"memory contract", "broke the contract"}, {"intake contract", "broke the contract"},
		{"gates fail", "boom"}, {"tests fail", "boom"}, {"request fail", "boom [secret]"},
	} {
		t.Run(c.broken, func(t *testing.T) {
			t.Parallel()
			j, repo := external(t, "stop")
			write(t, j.dir+"/break", c.broken)
			out, _ := j.run("run")
			if !strings.Contains(out, c.want) {
				t.Errorf("want %q in\n%s", c.want, out)
			}
			if p := j.s.pulls(t, repo); len(p) != 0 {
				t.Errorf("requests: %+v", p)
			}
			if b := j.s.branches(t, repo); len(b) != 1 && !strings.HasPrefix(c.broken, "request ") {
				t.Errorf("branches: %v", b)
			}
		})
	}
	t.Run("control: exit 10 is tried again", func(t *testing.T) {
		t.Parallel()
		j, repo := external(t, "retry")
		write(t, j.dir+"/break", "plan retry")
		j.must(t, "run")
		if n := len(j.s.pulls(t, repo)); n != 1 {
			t.Errorf("%d requests", n)
		}
		var keys []string
		for _, c := range j.calls(t) {
			if c.Port == "plan" && c.Verb == "start" {
				keys = append(keys, c.Key)
			}
		}
		if len(keys) != 2 || keys[0] != keys[1] {
			t.Errorf("the second try has another key: %v", keys)
		}
	})
}

func TestAnExternalWatcherLeadsToOurOwnRevert(t *testing.T) {
	t.Parallel()
	j, repo := external(t, "watcher")
	j.must(t, "run")
	j.s.merge(t, repo, j.s.pulls(t, repo)[0], "merge")
	write(t, j.dir+"/break", "after_merge no")
	j.must(t, "after-merge")
	p := j.s.pulls(t, repo)
	if len(p) != 2 || !p[1].Draft || !strings.Contains(p[1].Body, "looked") {
		t.Errorf("%+v", p)
	}
}
