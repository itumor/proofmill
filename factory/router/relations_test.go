package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/order"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// matcher is a crew whose planner model follows a script when it compares tickets.
type matcher struct {
	*crew
	texts   map[string]string // the body of each ticket
	answers map[string]string // what the model writes about a ticket; without one there is no relation
	fails   error
	usd     float64
	drain   error
	role    string // that has a model; empty: planner

	asked []string // the tickets that the model was asked about
	saw   []string // the other tickets that it got each time, as text
}

func newMatcher(t *testing.T) *matcher {
	return &matcher{crew: newCrew(t, map[string]string{"T-1": "a.go", "T-2": "b.go", "T-3": "c.go"}),
		texts:   map[string]string{"T-1": "Build the table of orders.", "T-2": "Show the table of orders on the page.", "T-3": "Something else."},
		answers: map[string]string{}}
}

func (m *matcher) Ticket(ctx context.Context, i domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, given, err := m.crew.Ticket(ctx, i)
	t.Body = m.texts[t.Key]
	return t, given, err
}

func (m *matcher) Worker(role string) (ports.Worker, error) {
	if want := m.role; role != want && (want != "" || role != "planner") && role != "writer" {
		return ports.Worker{}, errors.New("no harness for role " + role)
	}
	return ports.Worker{Image: "i", Model: "m/" + role}, nil
}

// brain is the sandbox of the model.
type brain struct {
	ports.Sandbox
	*matcher
}

func (b brain) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	b.asked = append(b.asked, r.Ticket.Key)
	files, err := filepath.Glob(filepath.Join(r.Source, "tickets", "*.json"))
	if err != nil {
		return ports.Outcome{}, err
	}
	all := ""
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return ports.Outcome{}, err
		}
		all += string(raw)
	}
	b.saw = append(b.saw, all)
	out := ports.Outcome{Usage: contract.Usage{USD: b.usd, Measured: true}}
	if b.fails != nil {
		return out, b.fails
	}
	answer := b.answers[r.Ticket.Key]
	if answer == "" {
		answer = `{"relations":[]}`
	}
	return out, os.WriteFile(filepath.Join(r.Result, "relations.json"), []byte(answer), 0o600)
}

// want is one look at a ticket, as after a restart.
func (m *matcher) want(key, want string) {
	m.t.Helper()
	book, err := ledger.Open(filepath.Join(m.dir, "route"))
	if err != nil {
		m.t.Fatal(err)
	}
	r := &Router{cfg: m.cfg, log: m.log, actor: "test", Intake: m, planner: m, gates: yes{}, forge: m, ledger: book, models: m, sandbox: brain{matcher: m},
		writer: hand{crew: m.crew}, checks: []ports.Check{m}, data: m.dir, Trace: m.dir, Drain: func() error { return m.drain }}
	r.route.To.Repos, r.route.Orchestrate = []string{"a/app"}, !m.off
	r.Do(m.t.Context(), domain.Issue{Identifier: key})
	got := r.Results()[0]
	if s := strings.TrimSpace(got.State + " " + got.Reason); s != want {
		m.t.Errorf("%s: %q, wanted %q", key, s, want)
	}
}

func (m *matcher) wasAsked(want ...string) {
	m.t.Helper()
	if !slices.Equal(m.asked, want) {
		m.t.Errorf("the model was asked about %v, wanted %v", m.asked, want)
	}
}

// answer is the last thing that the log has about a comparison of the ticket.
func (m *matcher) answer(key string) (a order.Answer, found int) {
	m.t.Helper()
	recs, err := m.log.Records()
	if err != nil {
		m.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Job == key && r.Action == order.Compared {
			a, found = order.Answer{}, found+1
			if err := json.Unmarshal(r.Detail, &a); err != nil {
				m.t.Fatal(err)
			}
		}
	}
	return a, found
}

func says(kind, key, quote string) string {
	b, _ := json.Marshal(map[string]any{"relations": []order.Relation{{Kind: kind, Ticket: key, Quote: quote}}})
	return string(b)
}

const heldByT1 = `waiting waits for T-1: needs it, the ticket says "Show the table of orders" (orchestrate)`

func TestRelationsAskedOnceAfterThePlan(t *testing.T) {
	m := newMatcher(t)
	m.answers["T-2"] = says("needs", "T-1", "Show the  table\nof orders")
	m.usd = 0.5
	m.want("T-1", "opened")
	m.wasAsked() // there was no other ticket
	m.want("T-2", heldByT1)
	m.wasAsked("T-2")
	if a := m.actions("T-2"); slices.Index(a, "plan") > slices.Index(a, order.Compared) || slices.Contains(a, "gate.plan") {
		t.Errorf("the log says %v", a)
	}
	if !strings.Contains(m.saw[0], m.texts["T-1"]) || !strings.Contains(m.saw[0], `"older": true`) || strings.Contains(m.saw[0], m.texts["T-2"]) {
		t.Errorf("the model saw %s", m.saw[0])
	}
	if a, n := m.answer("T-2"); n != 1 || a.Compared != 1 || a.Model != "m/planner" || a.Text != contract.TextHash("one", m.texts["T-2"]) {
		t.Errorf("%d records, the last is %+v", n, a)
	}
	before := m.size()
	m.want("T-2", heldByT1)
	m.want("T-2", heldByT1)
	m.wasAsked("T-2")
	if n := m.size(); n != before {
		t.Errorf("a ticket that still waits wrote %d records", n-before)
	}
	m.ends("T-1", "merged")
	m.want("T-2", "opened")
	m.wasAsked("T-2")
	m.planned("T-2", 1)

	// T-1 was compared before T-2, which it needs, had a plan. It is not asked again, so the answer about T-2 says it.
	m = newMatcher(t)
	m.texts["T-1"], m.texts["T-2"] = "Show the table of orders on the page.", "Build the table of orders."
	m.want("T-3", "opened")
	m.labels["T-1"] = "after:T-3"
	m.want("T-1", "waiting waits for T-3: label after:T-3 (orchestrate)")
	m.answers["T-2"] = says("needed", "T-1", "Show the table of orders")
	m.want("T-2", "opened")
	m.ends("T-3", "merged")
	m.want("T-1", strings.Replace(heldByT1, "T-1", "T-2", 1))
	m.ends("T-2", "merged")
	m.want("T-1", "opened")
	m.wasAsked("T-1", "T-2")

	// An answer without a relation counts too, and a new text gets a new question.
	m = newMatcher(t)
	m.want("T-1", "opened")
	m.labels["T-2"] = "after:T-1"
	const label = "waiting waits for T-1: label after:T-1 (orchestrate)"
	m.want("T-2", label)
	m.want("T-2", label)
	m.wasAsked("T-2")
	m.texts["T-2"] = "Another text."
	m.want("T-2", label)
	m.wasAsked("T-2", "T-2")

	// A person removes the relation.
	m = newMatcher(t)
	m.answers["T-2"] = says("needs", "T-1", "Show the table of orders")
	m.want("T-1", "opened")
	m.want("T-2", heldByT1)
	m.labels["T-2"] = "free:T-1"
	m.want("T-2", "opened")

	// It ends after a day.
	synctest.Test(t, func(t *testing.T) {
		m := newMatcher(t)
		m.answers["T-2"] = says("same", "T-1", "Show the table of orders")
		m.want("T-1", "opened")
		m.want("T-2", `waiting waits for T-1: both want the same thing, the ticket says "Show the table of orders" (orchestrate)`)
		time.Sleep(order.Trust)
		m.want("T-2", "opened")
		m.wasAsked("T-2")
	})

	// The role of the planner answers, a drain comes first, and a text with a secret goes nowhere.
	m = newMatcher(t)
	m.role = "thinker"
	p := m.cfg.Features["plan"]
	p.Settings = map[string]any{"model": "thinker"}
	m.cfg.Features["plan"] = p
	m.want("T-1", "opened")
	m.want("T-2", "opened")
	if a, _ := m.answer("T-2"); a.Model != "m/thinker" {
		t.Errorf("%q answered", a.Model)
	}
	m = newMatcher(t)
	m.texts["T-2"] += " " + fakePair
	m.want("T-1", "opened")
	m.want("T-3", "opened")
	m.wasAsked("T-3")
}

func TestRelationsMadeUpQuoteStarts(t *testing.T) {
	m := newMatcher(t)
	m.answers["T-2"] = `{"relations":[{"kind":"needs","ticket":"T-1","quote":"This needs the ticket T-1"},{"kind":"same","ticket":"T-1","quote":"the"},` +
		`{"kind":"needed","ticket":"T-1","quote":"Show the table of orders"},{"kind":"needs","ticket":"T-9","quote":"Show the table of orders"}]}`
	m.want("T-1", "opened")
	m.want("T-2", "opened")
	m.wasAsked("T-2")
	if a, n := m.answer("T-2"); n != 1 || len(a.Relations) != 0 || a.Dropped != 4 || a.Failed != "" {
		t.Errorf("%d records, the last is %+v", n, a)
	}
}

func TestRelationsFailedModelHoldsNobody(t *testing.T) {
	for name, set := range map[string]func(*matcher){
		"breaks":       func(m *matcher) { m.fails = errors.New("the model broke") },
		"no JSON":      func(m *matcher) { m.answers["T-2"] = "I think so" },
		"no list":      func(m *matcher) { m.answers["T-2"] = "{}" },
		"unknown kind": func(m *matcher) { m.answers["T-2"] = says("blocks", "T-1", "Show the table of orders") },
	} {
		m := newMatcher(t)
		m.want("T-1", "opened")
		set(m)
		m.want("T-2", "opened")
		if a, n := m.answer("T-2"); n != 1 || a.Failed == "" || len(a.Relations) != 0 {
			t.Errorf("%s: %d records, the last is %+v", name, n, a)
		}
		if slices.Contains(m.actions("T-2"), "recover") {
			t.Errorf("%s: it took a try", name)
		}
	}

	// Without a model for the role nobody is asked.
	m := newMatcher(t)
	m.role = "nobody"
	m.want("T-1", "opened")
	m.want("T-2", "opened")
	m.wasAsked()
	if _, n := m.answer("T-2"); n != 0 {
		t.Errorf("%d records", n)
	}

	// The money limit still stops the job. The answer is paid for, so the log keeps it.
	m = newMatcher(t)
	m.want("T-1", "opened")
	m.answers["T-2"], m.usd, m.cfg.Limits["usd_per_run"] = says("needs", "T-1", "Show the table of orders"), 5, 1
	book := m.size()
	m.want("T-2", "failed stopped: this run used 5.00 of 1.00 US dollars (usd_per_run)")
	if _, n := m.answer("T-2"); n != 1 || m.size() == book || slices.Contains(m.wrote, "T-2") {
		t.Errorf("%d records, and the writers of %v ran", n, m.wrote)
	}
}

func TestRelationsOffAsksNoModel(t *testing.T) {
	m := newMatcher(t)
	m.off = true
	m.answers["T-2"] = says("needs", "T-1", "Show the table of orders")
	m.want("T-1", "opened")
	m.want("T-2", "opened")
	m.wasAsked()
	if _, n := m.answer("T-2"); n != 0 {
		t.Errorf("%d records", n)
	}
}
