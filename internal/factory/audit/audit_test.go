package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTampering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"one", "two", "three", "four"} {
		if _, err := l.Append("me", a, "J-1", map[string]string{"html": "<a>&"}); err != nil {
			t.Fatal(err)
		}
	}
	seq, hash := l.Checkpoint()
	orig, _ := os.ReadFile(path)
	lines := strings.SplitAfter(strings.TrimSpace(string(orig))+"\n", "\n")[:4]

	// Someone who rewrites the whole file can build a valid chain. Only the checkpoint shows it.
	forged := filepath.Join(t.TempDir(), "f.jsonl")
	f, _ := Open(forged)
	for _, a := range []string{"one", "two", "THREE", "four"} {
		f.Append("me", a, "J-1", nil)
	}
	rewritten, _ := os.ReadFile(forged)

	for name, c := range map[string]struct{ text, want string }{
		"untouched (control)": {string(orig), ""},
		"changed":             {strings.Replace(string(orig), `"two"`, `"TWO"`, 1), "changed"},
		"removed":             {lines[0] + lines[2] + lines[3], "removed"},
		"cut off":             {lines[0] + lines[1], "truncated"},
		"emptied":             {"", "truncated"},
		"rewritten":           {string(rewritten), "changed"},
	} {
		os.WriteFile(path, []byte(c.text), 0o600)
		_, got, err := Verify(path, seq, hash)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

func TestReopenContinuesTheChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	for i := 1; i <= 3; i++ {
		l, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if r, _ := l.Append("me", "x", "J", json.RawMessage(`{"n":12345678901234567890}`)); r.Seq != i {
			t.Fatal(r.Seq)
		}
	}
	os.WriteFile(path, []byte("{}\n"), 0o600)
	if _, err := Open(path); err == nil {
		t.Fatal("opened a damaged log")
	}
}
