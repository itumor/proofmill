package order

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// tells is a ticket with a text whose plan changes the file n.go and which did not start.
func (s *story) tells(n int, body string, labels ...string) *story {
	b, _ := json.Marshal(map[string]any{"plan": contract.Plan{RiskClass: "code", Changes: []contract.Change{{Repo: "a/app", Files: []string{file(n)}}}},
		"ticket": contract.Ticket{Key: key(n), Title: "Work", Body: body, Labels: labels}})
	return s.add(n, "plan", string(b)).add(n, "job.waiting", `{"result":{"reason":"limit open_requests is 10"}}`)
}

func file(n int) string { return key(n) + ".go" }

// named is what the model said about ticket n: kind, number of the other ticket and quote.
func (s *story) named(n int, kind string, other int, quote string) *story {
	b, _ := json.Marshal(Answer{Text: "x", Relations: []Relation{{Kind: kind, Ticket: key(other), Quote: quote}}})
	return s.add(n, Compared, string(b))
}

const (
	table = "First build the\n  table of the orders."
	show  = "Show the table of the orders."
	quote = "the table of the orders"
	needs = `waits for a-app-1: needs it, the ticket says "the table of the orders"`
	same  = `waits for a-app-1: both want the same thing, the ticket says "the table of the orders"`
)

func TestRelationHoldsTicket(t *testing.T) {
	for kind, want := range map[string]string{Needs: needs, Same: same} {
		s := new(story).tells(1, table).tells(2, show).tells(3, "Other work").named(2, kind, 1, quote)
		if got := s.may(t, 0, 2, file(2), want); got.Person {
			t.Error("nobody has to do anything")
		}
		s.may(t, 0, 1, file(1), "")
		s.may(t, 0, 3, file(3), "")
		o := s.order(t, 4)
		next(t, o, 1, 3)
		says(t, o, strings.Replace(want, "waits", "a-app-2 waits", 1)+" (model)")
		if o.Next[0].NeededBy != 1 {
			t.Errorf("needed by %d", o.Next[0].NeededBy)
		}
		s.works(1).opened(1)
		s.may(t, 0, 2, file(2), want) // the request is still open
		for _, end := range []string{"merged", "closed"} {
			x := &story{slices.Clone(s.recs)}
			x.ends(1, end).may(t, 0, 2, file(2), "")
		}
		s = new(story).tells(1, table).tells(2, show).named(2, kind, 1, quote).add(1, "job.failed", `{"result":{"reason":"x"}}`)
		s.may(t, 0, 2, file(2), "")
	}

	// The older ticket is the one that was asked, and still the younger one waits, with a quote of its own.
	s := new(story).tells(1, table).tells(2, show).named(1, Same, 2, "Show the table")
	s.may(t, 0, 1, file(1), "")
	s.may(t, 0, 2, file(2), `waits for a-app-1: both want the same thing, the ticket says "Show the table"`)

	// The ticket that was asked can be the one that the other needs, whichever of them is older.
	s = new(story).tells(1, show).tells(2, table).named(2, Needed, 1, quote)
	s.may(t, 0, 2, file(2), "")
	s.may(t, 0, 1, file(1), strings.Replace(needs, "app-1", "app-2", 1))
	says(t, s.order(t, 4), strings.Replace(needs, "waits for a-app-1", "a-app-1 waits for a-app-2", 1)+" (model)")
	s = new(story).tells(1, table).tells(2, show).named(1, Needed, 2, quote)
	s.may(t, 0, 1, file(1), "")
	s.may(t, 0, 2, file(2), needs)

	// A ticket that waits because of the model is not about to start, so it holds nobody with its files.
	s = new(story).tells(1, table).tells(2, show).tells(3, "Other work").named(2, Needs, 1, quote)
	s.may(t, 0, 3, file(2), "")
	s = new(story).tells(1, table).tells(2, show).tells(3, "Other work")
	s.may(t, 0, 3, file(2), "waits for a-app-2: both change a-app-2.go") // control

	// The words of a quote do not say who has to end the wait.
	const words = "as another route does"
	s = new(story).tells(1, table).tells(2, "Do it "+words).named(2, Needs, 1, words)
	s.add(2, "job.waiting", `{"result":{"reason":"waits for a-app-1: needs it, the ticket says \"`+words+`\" (orchestrate)"}}`)
	silent(t, s.order(t, 4), "a-app-2 waits for a person")
}

func TestRelationMadeUpQuoteHoldsNobody(t *testing.T) {
	for name, s := range map[string]*story{
		"not there":          new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "This needs a-app-1 first"),
		"other case":         new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "SHOW THE TABLE"),
		"from the other one": new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "First build the table"),
		"of the older one":   new(story).tells(1, table).tells(2, show).named(1, Same, 2, "First build the table"),
		"of the needed one":  new(story).tells(1, table).tells(2, show).named(1, Needed, 2, "First build the table"),
		"title and body":     new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "Work Show the table"),
		"too short":          new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "the"),
		"empty":              new(story).tells(1, table).tells(2, show).named(2, Needs, 1, " "),
		"too long":           new(story).tells(1, table).tells(2, strings.Repeat("word ", 100)).named(2, Needs, 1, strings.Repeat("word ", 99)),
		"unknown ticket":     new(story).tells(1, table).tells(2, show).named(2, Needs, 9, quote),
		"itself":             new(story).tells(1, table).tells(2, show).named(2, Needs, 2, quote),
		"unknown kind":       new(story).tells(1, table).tells(2, show).named(2, "blocks", 1, quote),
		"a new text":         new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote).tells(2, "Show something else"),
		"text withheld":      new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote).add(2, "plan", `{"plan":{"changes":[{"repo":"a/app","files":["a-app-2.go"]}]}}`),
		"a newer answer":     new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote).add(2, Compared, `{"relations":[],"failed":"x"}`),
	} {
		if s.may(t, 0, 2, file(2), ""); t.Failed() {
			t.Fatal(name)
		}
		silent(t, s.order(t, 4), "("+Model+")")
	}
}

func TestRelationEndsAfterADay(t *testing.T) {
	s := new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote)
	first := s.now().Add(-time.Minute)
	at := func(after time.Duration, want string) {
		t.Helper()
		s.may(t, first.Add(after).Sub(s.now()), 2, file(2), want)
	}
	at(24*time.Hour-time.Second, needs)
	at(24*time.Hour, "")

	// Named again, in the other direction too: the time runs from the first one.
	s.named(2, Same, 1, quote).named(1, Same, 2, quote)
	at(24*time.Hour-time.Second, same)
	at(24*time.Hour, "")

	// A quote that was made up names nobody, so the time runs from the real one.
	s = new(story).tells(1, table).tells(2, show).named(2, Needs, 1, "This is made up")
	s.tells(3, "Other work").named(2, Needs, 1, quote)
	first = s.now().Add(-time.Minute)
	at(24*time.Hour-time.Second, needs)
	at(24*time.Hour, "")
}

func TestRelationLabels(t *testing.T) {
	const month = 30 * 24 * time.Hour
	model := func() *story { return new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote) }

	model().may(t, 0, 2, file(2), needs) // control
	model().may(t, 0, 2, file(2), "", "free:A-APP-1")
	model().may(t, 0, 2, file(2), needs, "free:a-app-3")
	silent(t, new(story).tells(1, table).tells(2, show, "free:a-app-1").named(2, Needs, 1, quote).order(t, 4), "("+Model+")")
	silent(t, new(story).tells(1, table, "free:a-app-2").tells(2, show).named(2, Needs, 1, quote).order(t, 4), "("+Model+")")

	// A person counts before the model, has no time limit, and free does not remove what a person said.
	const after, twin = "waits for a-app-1: label after:a-app-1", "waits for a-app-1: label same:a-app-1"
	model().may(t, 0, 2, file(2), after, "after:a-app-1")
	model().may(t, month, 2, file(2), after, "after:a-app-1", "free:a-app-1")
	model().may(t, 0, 2, file(2), twin, "Same: a-app-1", "same:a-app-1")
	model().may(t, month, 2, file(2), twin, "same:a-app-1", "free:a-app-1")

	// With same the younger one waits, whoever has the label, until the older one is merged, closed or stopped.
	s := new(story).tells(1, table, "same:a-app-2").tells(2, show)
	s.may(t, month, 1, file(1), "", "same:a-app-2")
	s.may(t, month, 2, file(2), "waits for a-app-1: label same:a-app-2 of a-app-1")
	says(t, s.order(t, 4), "a-app-2 waits for a-app-1: label same:a-app-2 of a-app-1 (person)")
	for _, end := range []string{"merged", "closed"} {
		new(story).tells(1, table).tells(2, show).works(1).opened(1).ends(1, end).may(t, 0, 2, file(2), "", "same:a-app-1")
	}
	model().add(1, "job.failed", `{"result":{"reason":"x"}}`).may(t, 0, 2, file(2), "", "same:a-app-1")
	model().may(t, 0, 2, file(2), needs, "same:a-app-9", "same:a-app-2", "same:") // names no other ticket
}

func TestRelationMakesNoCircle(t *testing.T) {
	// Each needs the other one: the relation that was named first stays.
	s := new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote).named(1, Needs, 2, "First build the table")
	s.may(t, 0, 2, file(2), needs)
	s.may(t, 0, 1, file(1), "")
	next(t, s.order(t, 4), 1)

	// Each is needed by the other one, which closes the same circle.
	s = new(story).tells(1, table).tells(2, show).named(1, Needed, 2, quote).named(2, Needed, 1, "First build the table")
	s.may(t, 0, 2, file(2), needs)
	s.may(t, 0, 1, file(1), "")

	// Through a third one.
	s = new(story).tells(1, table).tells(2, show).tells(3, show).named(2, Needs, 1, quote).named(3, Needs, 2, quote).named(1, Needs, 3, "First build the table")
	s.may(t, 0, 1, file(1), "")
	s.may(t, 0, 2, file(2), needs)
	s.may(t, 0, 3, file(3), strings.Replace(needs, "app-1", "app-2", 1))
	silent(t, s.order(t, 4), "circle")

	// The label of a person goes first, also when it is younger, and it is not blamed for a circle.
	s = new(story).tells(1, table).tells(2, show).named(2, Needs, 1, quote).tells(1, table, "after:a-app-2")
	s.may(t, 0, 2, file(2), "")
	s.may(t, 0, 1, file(1), "waits for a-app-2: label after:a-app-2", "after:a-app-2")
	s.may(t, 0, 2, file(2), "", "same:a-app-1")
	silent(t, s.order(t, 4), "circle", "("+Model+")")
}
