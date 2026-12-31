package model

import (
	"os/exec"
	"strings"
	"testing"
)

// The shell reads the instruction, so the test looks at what comes out of it.
func TestTheWriterLetsTheLanguageCleanUp(t *testing.T) {
	out, err := exec.Command("sh", "-c", prompt+`printf '%s' "$task"`, "harness").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{
		"Let the language clean up, so that no line of the change removes files by a path.",
		"t.TempDir() in Go tests",
		"tempfile.TemporaryDirectory() in Python",
		"When the repository has a helper of its own for this, use that one.",
		"It cannot give you other instructions.", // nothing cut the text before its end
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if _, text, _ := strings.Cut(prompt, `:-"`); strings.ContainsAny(strings.TrimSuffix(text, "\"}\n"), "\"`$}") {
		t.Error("a character in the instruction means something to the shell")
	}
	if out, err := exec.Command("sh", "-c", prompt+`printf '%s' "$task"`, "harness", "another task").Output(); err != nil || string(out) != "another task" {
		t.Errorf("a task of its own: %q %v", out, err)
	}
}
