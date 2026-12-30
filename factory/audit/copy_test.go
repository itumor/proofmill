package audit

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A backup is checked without a checkpoint, so the chain alone has to show a changed line.
func TestVerifyFindsAChangedLineInACopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"one", "two", "three"} {
		if _, err := l.Append("me", a, "J-1", nil); err != nil {
			t.Fatal(err)
		}
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "audit.jsonl")
	for _, c := range []struct {
		text    []byte
		bad     int
		problem string
	}{
		{text, 0, ""},
		{bytes.Replace(text, []byte(`"two"`), []byte(`"TWO"`), 1), 2, "changed"},
	} {
		if err := os.WriteFile(backup, c.text, 0o600); err != nil {
			t.Fatal(err)
		}
		if bad, problem, err := Verify(backup, 0, ""); err != nil || bad != c.bad || problem != c.problem {
			t.Errorf("got %d %q %v, want %d %q", bad, problem, err, c.bad, c.problem)
		}
	}
}
