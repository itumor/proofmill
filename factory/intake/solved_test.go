package intake

import (
	"strings"
	"testing"
	"time"
)

func TestSolvedTicketClosesFromItsFirstStatus(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			todo := tr.status["todo"]
			b.set("", "", todo, false)
			e := b.ended(t, tr)
			e.Moved = time.Time{}
			before := b.calls()
			if kept, err := tr.Close(t.Context(), e); err != nil || b.conn.Type != "github" && b.conn.Type != "gitlab" && b.conn.Type != "gitea" && !strings.Contains(kept, "somebody moved") {
				t.Fatalf("control: %q %v", kept, err)
			}
			if b.calls() != before {
				t.Fatal("control: a ticket that was moved was written to")
			}
			e.First = true
			for n := range 2 {
				if kept, err := tr.Close(t.Context(), e); kept != "" || err != nil {
					t.Fatal(kept, err)
				}
				if _, _, closed := b.ticket(); !closed || len(b.comments()) != 1 {
					t.Errorf("call %d: closed %v, comments %q", n+1, closed, b.comments())
				}
			}
		})
	}
	// In any other status somebody has it in hand.
	for name, b := range boards(t) {
		tr := b.open(t)
		e := b.ended(t, tr)
		e.First = true
		if kept, err := tr.Close(t.Context(), e); err != nil || !strings.Contains(kept, "somebody moved") || len(b.comments()) != 0 {
			t.Errorf("%s: %q %v", name, kept, err)
		}
	}
}
