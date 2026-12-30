package govern

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// nightBin is the program with a stand-in for the check whether a project is ready. Everything else is the
// program as people get it.
func nightBin(t *testing.T) string {
	t.Helper()
	standin, err := filepath.Abs("testdata/standin.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	extra, err := filepath.Abs("../../cmd/sortie/standin.go")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"Replace": map[string]string{extra: standin}})
	overlay, out := filepath.Join(t.TempDir(), "overlay.json"), filepath.Join(t.TempDir(), "proofmill")
	if err := os.WriteFile(overlay, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := exec.Command("go", "build", "-overlay", overlay, "-o", out, "../../cmd/sortie").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	return out
}

// issue returns the state of a ticket.
func (l *line) issue(n int) string {
	l.t.Helper()
	var i struct{ State string }
	if c := l.api(l.t, "GET", fmt.Sprintf("/repos/%s/issues/%d", l.full, n), nil, &i); c != 200 {
		l.t.Fatal("issue:", c)
	}
	return i.State
}

func (l *line) open(lines string) {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join(l.dir, "open.txt"), []byte(lines), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func TestADarkProjectOnGitea(t *testing.T) {
	t.Parallel()
	const low = "Checked after the merge: 11 of 20 tickets, the target is all."
	l := newLine(t)
	l.bin = nightBin(t)
	l.save(strings.Replace(l.config, "    autonomy: auto_now", "    name: Night\n    mode: dark", 1))
	l.open(low)
	if out := l.factory("--role", "admin", "dark-on", "Night"); !strings.Contains(out, low) || l.last(0, "dark.on") != "" {
		t.Fatal("it was turned on with an open condition: ", out)
	}
	l.open("")
	l.factory("--role", "admin", "dark-on", "Night")
	if l.last(0, "dark.on") == "" {
		t.Fatal("an admin cannot turn it on")
	}

	// The first ticket needs nobody. The second one changes the CI, and that needs a person in the dark too.
	guarded := l.write(l.server, strings.NewReplacer("repair a.py", "add a CI", "[a.py, ", "[", "risk_class: code", "risk_class: ci_config", "grep -q 'x [*] y' a.py", "grep -q push .gitea/workflows/ci.yml").Replace(l.text("a.py", "WITHCI")))
	n := l.write(l.server, l.text("a.py", ""))
	passed := map[string]bool{}
	green := func() {
		var all []merge
		l.api(t, "GET", "/repos/"+l.full+"/pulls?state=all", nil, &all)
		for _, p := range all {
			for _, commit := range []string{p.Head.SHA, p.Commit} {
				if commit != "" && !passed[commit] && (p.Merged || commit == p.Head.SHA) {
					l.ci(commit, "success")
					passed[commit] = true
				}
			}
		}
	}
	l.watch(func() bool {
		green()
		return l.issue(n) == "closed" && l.last(guarded, "autonomy.opened") != "" && passed[l.request(guarded).Head.SHA]
	})
	if p := l.request(n); !p.Merged || l.last(n, "autonomy.merging") == "" || l.last(n, "ticket.closed") == "" {
		t.Errorf("the ticket is closed, and the factory did not merge its request: %+v", p)
	}
	if p := l.request(guarded); p.State != "open" || !passed[p.Head.SHA] || !strings.Contains(l.last(guarded, "autonomy.opened"), `"level":"propose"`) || l.issue(guarded) != "open" {
		t.Errorf("a protected class did not wait for a person: %+v %s", p, l.last(guarded, "autonomy.opened"))
	}

	// A number falls while a request is open. It stays with a person, also when the number is good again and
	// the program starts anew. An admin can turn the dark on again, for the requests that come after that.
	next := l.write(l.server, l.text("b.py", ""))
	l.opened(next)
	l.open(low)
	l.factory("autonomy")
	if got := l.last(0, "dark.off"); !strings.Contains(got, low) {
		t.Fatal("the log does not say which number ended it: ", got)
	}
	l.open("")
	began := time.Now()
	l.until("a time in which it would have merged", func() bool {
		if l.request(next).Merged {
			t.Fatal("merged after the dark had ended")
		}
		return time.Since(began) > 75*time.Second
	})
	l.factory("--role", "admin", "dark-on", "Night")
	if out := l.factory("autonomy", "--queue"); !strings.Contains(out, "open before an admin turned the dark on") {
		t.Error("the request from before does not stay with a person: ", out)
	}
	if l.last(0, "dark.off") == "" || l.request(next).Merged || l.request(guarded).Merged {
		t.Error("something merged that a person decides on")
	}
}
