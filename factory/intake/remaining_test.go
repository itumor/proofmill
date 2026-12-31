package intake

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func TestRemainingIsAFieldOfThePlan(t *testing.T) {
	const rest = "  acceptance_checks: [{ name: a, command: go test ./... }]\n  expected_result: ok\n"
	read := func(text string) (*contract.Plan, error) {
		written, err := planInText(text)
		if err != nil {
			return nil, err
		}
		return written.plan([]string{"a/b"})
	}
	for text, want := range map[string]string{planLines + rest: "", planLines + rest + "  remaining: the second step\n": "the second step"} {
		p, err := read(text)
		if err != nil || p.Remaining != want {
			t.Fatalf("%q: %+v %v", want, p, err)
		}
		if err := contract.ValidatePlan(*p); err != nil {
			t.Error(err)
		}
	}
	// Read as no text, each of these would close a ticket that is not done.
	for _, bad := range []string{"  remaining:\n", "  remaining: \"\"\n", "  remaining: ' '\n", "  remaining: [a, b]\n", "remaining: outside\n"} {
		if p, err := read(planLines + rest + bad); err == nil {
			t.Errorf("%q was accepted: %+v", bad, p)
		}
	}

	// A ticket file in JSON.
	for value, want := range map[string]string{`"the second step"`: "the second step", `""`: "", `null`: ""} {
		file := filepath.Join(t.TempDir(), "T-1.json")
		if err := os.WriteFile(file, []byte(`{"key":"T-1","title":"t","author":"a","plan":{"scope":"s","files":["a"],"remaining":`+value+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		tk, err := readTicket(file)
		if err != nil {
			t.Fatal(err)
		}
		if p, err := tk.plan([]string{"a/b"}); (err == nil) != (want != "") || err == nil && p.Remaining != want {
			t.Errorf("%s: %+v %v", value, p, err)
		}
	}
}

func TestAPartTakesTheLabelsAway(t *testing.T) {
	for name, b := range boards(t) {
		t.Run(name, func(t *testing.T) {
			tr := b.open(t)
			e := b.ended(t, tr)
			var p ports.Parter = tr
			for n := range 2 { // twice changes nothing
				before := b.calls()
				if kept, err := p.Part(t.Context(), e); kept != "" || err != nil {
					t.Fatal(kept, err)
				}
				status, labels, closed := b.ticket()
				if closed || len(b.comments()) != 1 || tr.labelled() && !slices.Equal(labels, []string{"bug"}) || !tr.labelled() && status != "In Review" {
					t.Errorf("call %d: %s %v, closed %v, comments %q", n+1, status, labels, closed, b.comments())
				}
				if n == 1 && b.calls() != before {
					t.Error("the second call wrote something")
				}
			}
		})
	}

	// The run ended before the orchestrator moved the ticket on.
	for name, b := range boards(t) {
		tr := b.open(t)
		if !tr.labelled() {
			continue
		}
		b.set("", "", "factory", false)
		e := b.ended(t, tr)
		e.Newest = true
		kept, err := tr.Part(t.Context(), e)
		if _, labels, closed := b.ticket(); kept != "" || err != nil || closed || !slices.Equal(labels, []string{"bug"}) {
			t.Errorf("%s: %q %v, closed %v, labels %v", name, kept, err, closed, labels)
		}
	}

	// A person was there, so nothing is written.
	for what, c := range map[string]struct {
		do   func(*board)
		want string
	}{
		"text":   {func(b *board) { b.set("", "another", "", false) }, "changed the text"},
		"closed": {func(b *board) { b.set("", "", "", true) }, "closed the ticket already"},
		"moved":  {func(b *board) { b.set("", "", b.word("blocked", "To Do", "Todo"), false) }, "somebody moved the ticket"},
		"opened": {func(b *board) { b.reopen(time.Now().Add(time.Hour)) }, "opened the ticket again"},
	} {
		for name, b := range boards(t) {
			if b.reopen == nil && what == "opened" {
				continue // Linear is not asked
			}
			tr := b.open(t)
			e := b.ended(t, tr)
			c.do(b)
			before := b.calls()
			if kept, err := tr.Part(t.Context(), e); err != nil || !strings.Contains(kept, c.want) || b.calls() != before {
				t.Errorf("%s, %s: %q %v, %d writes", name, what, kept, err, b.calls()-before)
			}
		}
	}
}

// A webhook stores the ticket as a file. A plan without the field must not come back with an empty one.
func TestAWebhookKeepsWhatIsLeft(t *testing.T) {
	for name, c := range map[string]struct {
		field, want string
		refused     bool
	}{
		"none":  {},
		"text":  {field: `,"remaining":"the second step"`, want: "the second step"},
		"empty": {field: `,"remaining":""`, refused: true},
		"null":  {field: `,"remaining":null`, refused: true},
	} {
		dir := t.TempDir()
		event := []byte(`{"key":"1","title":"t","author":"a","plan":{"scope":"s","files":["a"]` + c.field + `}}`)
		for i := range 2 { // the same event again is no other ticket
			if created, err := (receiver{dir: dir}).store(event); err != nil || created != (i == 0) {
				t.Fatal(name, i, created, err)
			}
		}
		tk, err := readTicket(filepath.Join(dir, "webhook_1.json"))
		if err != nil {
			t.Fatal(name, err)
		}
		if p, err := tk.plan([]string{"a/b"}); (err != nil) != c.refused || err == nil && p.Remaining != c.want {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
}
