package provider

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
)

// engineRun lets a program return diff for a small source, and returns the source and the result.
func engineRun(t *testing.T, diff, start string) (source, result string, err error) {
	t.Helper()
	p, dir := parse(t, `in=$(cat); case "$1" in start) `+start+` echo '{"output":{"handle":"h"}}';; status) cat answer;; cancel) echo '{"output":{"state":"cancelled"}}';; esac`, nil)
	b, _ := json.Marshal(map[string]any{"output": map[string]any{"state": "succeeded", "patch": diff}})
	if err := os.WriteFile(filepath.Join(dir, "answer"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	source, result = filepath.Join(dir, "source"), filepath.Join(dir, "result")
	for name, text := range map[string]string{"a.txt": "one\n", ".git/config": "[core]\n"} {
		os.MkdirAll(filepath.Dir(filepath.Join(source, name)), 0o700)
		if err := os.WriteFile(filepath.Join(source, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.Mkdir(result, 0o700)
	_, err = Sandbox{p}.Run(t.Context(), ports.Run{Image: "x", Source: source, Command: []string{"x"}, Result: result, Limits: contract.Limits{CPU: 1, MemoryMB: 1, TimeoutS: 20},
		Plan: contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: "a/b", Files: []string{"a.txt"}}}, AcceptanceChecks: []contract.Check{{Name: "n", Command: "c"}}}})
	return source, result, err
}

const newFile = "diff --git a/%s b/%s\nnew file mode %m\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1 @@\n+%t\n"

func adds(name, mode, text string) string {
	return strings.NewReplacer("%s", name, "%m", mode, "%t", text).Replace(newFile)
}

func TestTheEngineGetsACopyAndReturnsAPatch(t *testing.T) {
	good := "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-one\n+two\n"
	// The program also rewrites the archive that it got. That must change neither side.
	source, result, err := engineRun(t, good, `echo broken > "$(printf %s "$in" | sed 's/.*"source_archive":"\([^"]*\)".*/\1/')";`)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(result, "a.txt")); string(b) != "two\n" {
		t.Errorf("result: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(source, "a.txt")); string(b) != "one\n" {
		t.Errorf("the clean clone changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(result, ".git")); err == nil {
		t.Error("git data reached the result")
	}
}

func TestAHostileEnginePatchStaysOut(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := strings.Replace(adds("link", "120000", outside), "+"+outside+"\n", "+"+outside+"\n\\ No newline at end of file\n", 1)
	for name, diff := range map[string]string{
		"git config":        adds(".git/config", "100644", "[core]"),
		"git config, case":  adds(".GIT/config", "100644", "[core]"),
		"nested git":        adds("x/.git/config", "100644", "[core]"),
		"parent folder":     adds("../escape", "100644", "x"),
		"through a link":    strings.Replace(link, outside, filepath.Dir(outside), 2) + adds("link/outside", "100644", "gone"),
		"binary bomb":       "diff --git a/b b/b\nnew file mode 100644\nindex 0000000..1111111\nGIT binary patch\nliteral 1000000000\n",
		"copy many times":   "diff --git a/a.txt b/b.txt\nsimilarity index 100%\ncopy from a.txt\ncopy to b.txt\n",
		"too large a patch": adds("big", "100644", strings.Repeat("x", patch.MaxBytes)),
	} {
		_, result, err := engineRun(t, diff, "")
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if b, _ := os.ReadFile(outside); string(b) != "keep\n" {
			t.Fatalf("%s: wrote outside", name)
		}
		if _, err := os.Stat(filepath.Join(result, "..", "escape")); err == nil {
			t.Errorf("%s: wrote next to the result", name)
		}
	}

	// A link alone is a file of the patch. The router must see it as a link, never read through it,
	// and refuse it.
	source, result, err := engineRun(t, link, "")
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(source, ".git"))
	id := []string{"-c", "user.name=t", "-c", "user.email=t@localhost"}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, append(id, "commit", "-qm", "base")} {
		if _, err := patch.Git(t.Context(), source, nil, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	diff, err := patch.Diff(t.Context(), source, result)
	if err != nil || !bytes.Contains(diff, []byte("120000")) || bytes.Contains(diff, []byte("keep")) {
		t.Fatalf("%v\n%s", err, diff)
	}
	if _, err := patch.Apply(t.Context(), source, diff, []string{"link", "a.txt"}, nil); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Error("a link to the outside is accepted:", err)
	}
}
