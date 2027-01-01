package outgoing

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const someFactory = "0123456789abcdef"

// reservation makes the commit in the clone and returns what would push it.
func (w *world) reservation(key, name, after, text string) Reservation {
	w.t.Helper()
	p := Reservation{Dir: w.dir, URL: w.url, Key: key, Name: name, After: after}
	if text == "" {
		text = p.Text(w.git("hash-object", "-w", "-t", "tree", "/dev/null"))
	}
	cmd := exec.Command("git", "-C", w.dir, "hash-object", "-w", "-t", "commit", "--stdin", "--literally")
	cmd.Stdin = strings.NewReader(text)
	out, err := cmd.Output()
	if err != nil {
		w.t.Fatal(err)
	}
	p.Commit = strings.TrimSpace(string(out))
	return p
}

func (w *world) reserved(key string) string {
	out, _ := exec.Command("git", "-C", w.url, "rev-parse", "--verify", "-q", "refs/proofmill/tickets/"+key).Output()
	return strings.TrimSpace(string(out))
}

func TestOnlyAPlainReservationIsPushed(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "b\n"})
	first := w.reservation("T-1", someFactory, "", "")
	if unclear, err := w.gate.Reserve(t.Context(), first); err != nil || unclear || w.reserved("T-1") != first.Commit {
		t.Fatalf("a plain reservation: %v", err)
	}
	second := w.reservation("T-1", someFactory, first.Commit, "")
	if _, err := w.gate.Reserve(t.Context(), second); err != nil || w.reserved("T-1") != second.Commit {
		t.Fatalf("a renewal: %v", err)
	}
	if len(w.box.runs) != 1 {
		t.Errorf("the same text was scanned %d times", len(w.box.runs))
	}
	free := w.reservation("T-1", "", second.Commit, "")
	if _, err := w.gate.Reserve(t.Context(), free); err != nil || w.reserved("T-1") != free.Commit || len(w.box.runs) != 2 {
		t.Fatalf("giving back: %v, %d scans", err, len(w.box.runs))
	}

	// Somebody who did not see the newest commit is refused, and nothing is overwritten.
	late := w.reservation("T-1", "fedcba9876543210", first.Commit, "")
	if unclear, err := w.gate.Reserve(t.Context(), late); !errors.Is(err, ErrRefused) || unclear || w.reserved("T-1") != free.Commit {
		t.Errorf("an old parent: %v, unclear %v", err, unclear)
	}
	gone := w.reservation("T-5", someFactory, "", "")
	gone.URL = filepath.Join(t.TempDir(), "nowhere")
	if unclear, err := w.gate.Reserve(t.Context(), gone); err == nil || !unclear || errors.Is(err, ErrRefused) {
		t.Errorf("a server that is away: %v, unclear %v", err, unclear)
	}

	tree := w.git("hash-object", "-w", "-t", "tree", "/dev/null")
	full := w.git("rev-parse", "HEAD^{tree}")
	plain := Reservation{Key: "T-2", Name: someFactory}.Text(tree)
	for what, p := range map[string]Reservation{
		"a commit with a file":      w.reservation("T-2", someFactory, "", strings.Replace(plain, tree, full, 1)),
		"more text":                 w.reservation("T-2", someFactory, "", plain+"\nhost build-7\n"),
		"another author":            w.reservation("T-2", someFactory, "", strings.Replace(plain, "author proofmill", "author ann", 1)),
		"another date":              w.reservation("T-2", someFactory, "", strings.Replace(plain, "946684800", "946684801", 2)),
		"a parent that is not said": w.reservation("T-2", someFactory, "", strings.Replace(plain, "author", "parent "+w.base+"\nauthor", 1)),
		"another key":               w.reservation("T-2", someFactory, "", strings.Replace(plain, "T-2", "T-3", 1)),
		"a change":                  {Dir: w.dir, URL: w.url, Key: "T-2", Name: someFactory, Commit: w.base},
	} {
		scans := len(w.box.runs)
		if _, err := w.gate.Reserve(t.Context(), p); err == nil || w.reserved("T-2") != "" || len(w.box.runs) != scans {
			t.Errorf("%s was sent: %v", what, err)
		}
	}
	for _, key := range []string{"", "../heads/main", "-T", "T 2", "T-2:refs/heads/main", "T-2\nx", "*"} {
		if _, err := w.gate.Reserve(t.Context(), w.reservation(key, someFactory, "", "")); err == nil {
			t.Errorf("the key %q was sent", key)
		}
	}
	for _, name := range []string{"ann", "build-7.example.com", someFactory + "0"} {
		if _, err := w.gate.Reserve(t.Context(), w.reservation("T-2", name, "", "")); err == nil {
			t.Errorf("the name %q was sent", name)
		}
	}

	// The text of a reservation is scanned like everything else that leaves.
	if _, err := w.gate.Reserve(t.Context(), w.reservation(planted, someFactory, "", "")); Is(err) == nil || w.arrived() {
		t.Errorf("a key with a secret: %v", err)
	}
	var closed *Gate
	if _, err := closed.Reserve(t.Context(), w.reservation("T-4", someFactory, "", "")); err == nil || w.reserved("T-4") != "" {
		t.Errorf("without a scanner: %v", err)
	}
}
