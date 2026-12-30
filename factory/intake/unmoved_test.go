package intake

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The run ended before the orchestrator moved the ticket on, and the request is merged.
func TestCloseWithTheLabelOfTheStart(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			b.set("", "", b.word("factory", "To Do", "Todo"), false)
			e := b.ended(t, tr)
			e.Newest = true
			kept, err := tr.Close(t.Context(), e)
			if err != nil {
				t.Fatal(err)
			}
			_, labels, closed := b.ticket()
			if !tr.labelled() { // the log holds no status of these
				if closed || !strings.Contains(kept, "somebody moved the ticket") || len(b.comments()) != 0 {
					t.Errorf("%q, closed %v, comments %q", kept, closed, b.comments())
				}
				return
			}
			if kept != "" || !closed || len(b.comments()) != 1 || !slices.Equal(sorted(labels), []string{"bug", "proofmill-done"}) {
				t.Errorf("%q, closed %v, labels %v, comments %q", kept, closed, labels, b.comments())
			}
		})
	}
}

// Everything else that is not "review" was done by a person, or nobody can tell.
func TestAThirdStatusStaysOpen(t *testing.T) {
	for _, c := range []struct {
		what, start, now string
		newest           bool
		want             string
	}{
		{"a third status", "factory", "blocked", true, `somebody moved the ticket: its status is "" and not "proofmill-review"`},
		{"done by hand", "factory", "proofmill-done", true, `somebody moved the ticket: its status is "proofmill-done" and not "proofmill-review"`},
		{"a newer run", "factory", "factory", false, `somebody moved the ticket: its status is "factory" and not "proofmill-review"`},
		{"another label at the start", "proofmill-review", "factory", true, `somebody moved the ticket: its status is "factory" and not "proofmill-review"`},
	} {
		for name, b := range boards(t) {
			tr := b.open(t)
			if !tr.labelled() {
				continue
			}
			t.Run(fmt.Sprint(name, " ", c.what), func(t *testing.T) {
				b.set("", "", c.start, false)
				e := b.ended(t, tr)
				e.Newest = c.newest
				b.set("", "", c.now, false)
				before := b.calls()
				if kept, err := tr.Close(t.Context(), e); err != nil || kept != c.want {
					t.Errorf("%q %v, want %q", kept, err, c.want)
				}
				if _, _, closed := b.ticket(); closed || b.calls() != before {
					t.Error("the ticket was touched")
				}
			})
		}
	}
}

// The label of the start excuses nothing else that a person did.
func TestTheLabelOfTheStartKeepsTheOtherChecks(t *testing.T) {
	for what, c := range map[string]struct {
		do   func(*board)
		want string
	}{
		"another text":   {func(b *board) { b.set("", "another", "", false) }, "changed the text"},
		"closed already": {func(b *board) { b.set("", "", "", true) }, "closed the ticket already"},
		"opened again":   {func(b *board) { b.reopen(time.Now().Add(time.Hour)) }, "opened the ticket again"},
	} {
		for name, b := range boards(t) {
			tr := b.open(t)
			if !tr.labelled() {
				continue
			}
			t.Run(name+" "+what, func(t *testing.T) {
				b.set("", "", "factory", false)
				e := b.ended(t, tr)
				e.Newest = true
				c.do(b)
				before := b.calls()
				if kept, err := tr.Close(t.Context(), e); err != nil || !strings.Contains(kept, c.want) || b.calls() != before {
					t.Errorf("%q %v, want %q; %d writes", kept, err, c.want, b.calls()-before)
				}
			})
		}
	}
}
