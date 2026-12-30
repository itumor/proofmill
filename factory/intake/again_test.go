package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/itumor/proofmill/internal/domain"
)

// A second look adds what is new, and changes nothing below a job that may be at work.
func TestTheFolderIsReadAgain(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.yaml", "{key: A, title: old, author: ann, labels: [x]}")
	write("b.yaml", "{key: B, title: b, author: ann, labels: [x]}")
	write("c.yaml", "{key: C, title: c, author: ann}")
	write("bad.yaml", "{key: D}")
	e, refused := fileRoute(dir, "x")
	p, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	f := p.(*files)
	if _, err := f.Workflow(out); err != nil {
		t.Fatal(err)
	}
	listed := func() (keys []string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, "issues.json"))
		if err != nil {
			t.Fatal(err)
		}
		var issues []struct{ ID string }
		if err := json.Unmarshal(b, &issues); err != nil {
			t.Fatal(err)
		}
		for _, i := range issues {
			keys = append(keys, i.ID)
		}
		slices.Sort(keys)
		return keys
	}
	if got := listed(); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatal("control:", got)
	}

	write("a.yaml", "{key: A, title: new, author: ann, labels: [x]}")
	os.Remove(filepath.Join(dir, "b.yaml"))
	write("c.yaml", "{key: C, title: c, author: ann, labels: [x]}") // it gets its label now
	write("e.yaml", "{key: E, title: e, author: ann, labels: [x]}")
	write("n.yaml", "{key: N, title: n, author: ann}")
	for range 2 {
		if err := f.Again(); err != nil {
			t.Fatal(err)
		}
	}
	if got := listed(); !slices.Equal(got, []string{"A", "B", "C", "E"}) {
		t.Error("after another look:", got)
	}
	for key, title := range map[string]string{"A": "old", "B": "b", "C": "c", "E": "e"} {
		if got, _, err := f.Ticket(t.Context(), domain.Issue{Identifier: key}); err != nil || got.Title != title {
			t.Errorf("%s: %q %v", key, got.Title, err)
		}
	}
	if found, err := f.FindTicket(t.Context(), "N"); err != nil || len(found.Labels) != 0 {
		t.Error("a new ticket of another route is not found:", found, err)
	}
	if len(*refused) != 1 {
		t.Error("one bad file is in the log more than once:", *refused)
	}
	write("bad.yaml", "{key: D, title: d, oops: 1}")
	if err := f.Again(); err != nil || len(*refused) != 2 {
		t.Error("another mistake in it is not in the log:", *refused, err)
	}
}
