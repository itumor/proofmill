package ledger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLedger(t *testing.T) {
	l, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settled := func(key, print string) bool {
		_, s, err := l.Settled(key, print)
		if err != nil {
			t.Fatal(err)
		}
		return s != ""
	}
	first, edited := Print("ticket", 1), Print("ticket", 2)
	if settled("../A 1", first) {
		t.Error("a new ticket is settled")
	}
	l.Save("../A 1", first, "refused", "why", true)
	if !settled("../A 1", first) || settled("../A 1", edited) || settled("A-1", first) {
		t.Error("refused: only the same text of the same ticket is settled")
	}
	for i := range tries {
		if settled("B", first) {
			t.Error("gave up after", i)
		}
		l.Save("B", first, "failed", "no network", false) // costs nothing and does not count
		l.Save("B", first, "failed", "tests fail", true)
	}
	if !settled("B", first) || settled("B", edited) {
		t.Error("failed: want", tries, "tries for each text")
	}
	l.Save("C", first, "waiting", "", false)
	if settled("C", first) {
		t.Error("a waiting ticket must be looked at again")
	}
	for range 10 {
		l.Save("D", first, "failed", "no network", false)
	}
	if settled("D", first) {
		t.Error("a long outage ends a ticket")
	}
	if strings.EqualFold(l.Outbox("T-1"), l.Outbox("t-1")) || strings.EqualFold(l.Outbox("a_b"), l.Outbox("a b")) {
		t.Error("two tickets share one file")
	}
	if n := filepath.Base(l.file(strings.Repeat("../x", 500))); len(n) > 100 || strings.Contains(n, "/") {
		t.Error(n)
	}
	old := filepath.Join(l.dir, draft+"1")
	os.WriteFile(old, nil, 0o600)
	os.Chtimes(old, time.Time{}, time.Now().Add(-time.Hour))
	os.WriteFile(filepath.Join(l.dir, draft+"2"), nil, 0o600)
	Sweep(l.dir)
	if left, _ := filepath.Glob(filepath.Join(l.dir, draft+"*")); len(left) != 1 {
		t.Error("drafts:", left)
	}
}
