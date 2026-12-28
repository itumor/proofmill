package ledger

import "testing"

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
	l.Save("../A 1", first, "refused", "why")
	if !settled("../A 1", first) || settled("../A 1", edited) || settled("A-1", first) {
		t.Error("refused: only the same text of the same ticket is settled")
	}
	for i := range tries {
		if settled("B", first) {
			t.Error("gave up after", i)
		}
		l.Save("B", first, "failed", "no network")
	}
	if !settled("B", first) || settled("B", edited) {
		t.Error("failed: want", tries, "tries for each text")
	}
	l.Save("C", first, "waiting", "")
	if settled("C", first) {
		t.Error("a waiting ticket must be looked at again")
	}
}
