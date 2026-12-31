package intake

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func TestNoPlanComment(t *testing.T) {
	const text = "Proofmill: refused: no plan is possible: the code is not in the repo"
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			tk := b.ended(t, tr).Ticket
			status, labels, closed := b.ticket()
			labels = slices.Clone(labels)
			before := b.calls()
			var c ports.Commenter = tr
			if err := c.Comment(t.Context(), tk, text); err != nil {
				t.Fatal(err)
			}
			if got := b.comments(); len(got) != 1 || !strings.Contains(got[0], text) || b.calls() != before+1 {
				t.Errorf("comments %q, %d writes", got, b.calls()-before)
			}
			if s, l, c := b.ticket(); s != status || !slices.Equal(l, labels) || c != closed {
				t.Errorf("the ticket changed: %s %v %v", s, l, c)
			}

			tk.URL += "0"
			if err := c.Comment(t.Context(), tk, text); !errors.Is(err, ports.ErrOtherTicket) || len(b.comments()) != 1 {
				t.Errorf("another ticket: %v, comments %q", err, b.comments())
			}
		})
	}
}
