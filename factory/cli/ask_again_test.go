package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/orchestrator"
	"github.com/itumor/proofmill/internal/waittest"
)

func init() {
	ports.Register("plan", "street", func(ports.Env) (ports.Planner, error) { return theStreet, nil })
}

// theStreet is the street of the test that runs now.
var theStreet *street

// street is a yard with a forge whose requests the test merges. The planner answers at once for a ticket whose files
// it knows, and keeps every other job until the test lets it go.
type street struct {
	*yard
	files map[string]string // by ticket

	requests sync.Mutex
	state    map[string]string // of a request, by the end of its address
	asked    int               // how often somebody asked for the request of A
}

func (s *street) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	file := s.files[in.Ticket.Key]
	if file == "" {
		return s.yard.Plan(ctx, in)
	}
	s.started <- in.Ticket.Key
	return contract.Plan{Scope: "s", RiskClass: "code", ExpectedResult: "r", Changes: []contract.Change{{Repo: in.Repos[0], Files: []string{file}}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "true"}}}, contract.Usage{Measured: true}, nil
}

func (s *street) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, request, one := strings.Cut(r.URL.Path, "/pulls/")
	s.requests.Lock()
	defer s.requests.Unlock()
	if request == "main/proofmill/A" {
		s.asked++
	}
	switch state := s.state[request]; {
	case strings.HasSuffix(r.URL.Path, "/pulls"), strings.HasSuffix(r.URL.Path, "/reviews"), strings.HasSuffix(r.URL.Path, "/assignees"):
		fmt.Fprint(w, `[]`)
	case one && state == "":
		http.NotFound(w, r)
	case one:
		fmt.Fprintf(w, `{"number": 7, "html_url": "https://forge.example/7", "state": %q, "merged": %v, "mergeable": true, "base": {"ref": "main"}, "head": {"ref": "proofmill/A", "sha": "1111111111111111111111111111111111111111"}}`,
			strings.Replace(state, "merged", "closed", 1), state == "merged")
	default:
		fmt.Fprint(w, `{"default_branch":"main","permissions":{"push":true}}`)
	}
}

func (s *street) set(request, state string) {
	s.requests.Lock()
	defer s.requests.Unlock()
	s.state[request] = state
}

// merge gives A a merged request.
func (s *street) merge() {
	s.set("7", "merged")
	s.set("main/proofmill/A", "merged")
}

// questions is how often a job with the label after:A has asked the forge so far.
func (s *street) questions() int {
	s.requests.Lock()
	defer s.requests.Unlock()
	return s.asked
}

// more waits for n more questions.
func (s *street) more(n int, when string) {
	s.t.Helper()
	was := s.questions()
	waittest.Until(s.t, func() error {
		if now := s.questions(); now < was+n {
			return fmt.Errorf("%d of %d more questions %s", now-was, n, when)
		}
		return nil
	})
}

// newStreet is a factory with these projects, each one with the folder of its name. own are more lines of each route.
func newStreet(t *testing.T, side bool, own, more string, names ...string) *street {
	t.Helper()
	old := orchestrator.AskEvery
	orchestrator.AskEvery = tick
	t.Cleanup(func() { orchestrator.AskEvery = old })
	s := &street{files: map[string]string{}, state: map[string]string{}}
	forge := httptest.NewServer(s)
	t.Cleanup(forge.Close)
	lines := map[string]string{}
	for _, name := range names {
		lines[name] = own
	}
	text := yardFile(lines, "  after_labels: { on: true }\n"+more, names...)
	text = strings.Replace(text, "provider: yard", "provider: street", 1)
	text = strings.Replace(text, "side_by_side: true", fmt.Sprintf("side_by_side: %v", side), 1)
	s.yard = newYard(t, strings.Replace(text, "http://127.0.0.1:1", forge.URL, 1), names...)
	theStreet = s
	return s
}

// both runs a test for projects that take turns and for those that work side by side.
func both(t *testing.T, test func(t *testing.T, side bool)) {
	for name, side := range map[string]bool{"in turns": false, "side by side": true} {
		t.Run(name, func(t *testing.T) { test(t, side) })
	}
}

func (s *street) labelled(project, key, labels string) {
	s.t.Helper()
	part := filepath.Join(s.dir, project, "."+key)
	if err := errors.Join(os.WriteFile(part, fmt.Appendf(nil, "{key: %s, title: t, author: ann, labels: [%s]}", key, labels), 0o600),
		os.Rename(part, filepath.Join(s.dir, project, key+".yaml"))); err != nil {
		s.t.Fatal(err)
	}
}

// records counts what the log says about a ticket.
func (s *street) records(action, key string) (n int) {
	s.t.Helper()
	recs, err := audit.Read(audit.File(s.data))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action && r.Job == key {
			n++
		}
	}
	return n
}

func (s *street) recorded(action, key string) {
	s.t.Helper()
	waittest.Until(s.t, func() error {
		if s.records(action, key) == 0 {
			return fmt.Errorf("the log has no %s of %s", action, key)
		}
		return nil
	})
}

// add writes into the log what another part of the factory would write.
func (s *street) add(action, key string, detail map[string]any) {
	s.t.Helper()
	log, err := audit.Open(audit.File(s.data))
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := log.Append("test", action, key, detail); err != nil {
		s.t.Fatal(err)
	}
}

func (s *street) roundEnds(when string) {
	s.t.Helper()
	waittest.Until(s.t, func() error {
		if w := control.Watching(s.data); w == nil || w.Working {
			return errors.New("the round goes on " + when)
		}
		return nil
	})
}

func TestAfterStartsInTheSameRound(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		s := newStreet(t, side, "", "", "one")
		s.ticket("one", "A")
		s.labelled("one", "B", "after:A")
		s.ticket("one", "C")
		s.watch(time.Hour) // so there is one round
		if got := s.begins(2, "of the tickets that wait for nothing"); got[0] != "A" || got[1] != "C" {
			t.Fatal(got, "started")
		}
		s.recorded("job.waiting", "B")
		s.more(3, "while the others work")
		s.nothing("before the merge")
		s.free("A") // it ends, and its request is merged later
		s.recorded("job.failed", "A")
		s.more(2, "while only the third job works")
		s.merge()
		s.starts("B", "after the merge, while the third job works")
		if s.now("C") != 1 {
			t.Error("the third job has ended")
		}
		if n := s.records("job.waiting", "B"); n != 1 {
			t.Errorf("the log says %d times that the ticket waits", n)
		}
		s.free("B")
		s.recorded("job.failed", "B")
		s.nothing("of a ticket that failed in this round")
	})
}

func TestOrchestrateStartsInTheSameRound(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		s := newStreet(t, side, "    orchestrate: true\n", "", "one")
		s.files["B"] = "x.go"
		s.add("plan", "A", map[string]any{"plan": map[string]any{"risk_class": "code", "changes": []any{map[string]any{"repo": "a/one", "files": []string{"x.go"}}}}})
		s.add("gate.plan", "A", map[string]any{"allow": true})
		s.add("job.opened", "A", map[string]any{"result": map[string]any{"requests": []string{"https://forge.example/7"}}})
		s.ticket("one", "B")
		s.ticket("one", "C")
		s.watch(time.Hour)
		s.begins(2, "of the planner")
		s.recorded("job.waiting", "B")
		s.nothing("before the merge") // many questions later there is still one plan
		if n := s.records("job.waiting", "B"); n != 1 || s.records("gate.plan", "B") != 0 {
			t.Errorf("the log says %d times that the ticket waits, and %d times that it starts", n, s.records("gate.plan", "B"))
		}
		s.add("request.state", "A", map[string]any{"repo": "a/one", "url": "https://forge.example/7", "state": "merged", "merged_at": time.Now().UTC()})
		s.starts("B", "with a new plan, because the merge changed its file")
		s.recorded("gate.plan", "B")
		if s.now("C") != 1 {
			t.Error("the third job has ended")
		}
	})
}

func TestHoldOverlapStartsInTheSameRound(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		s := newStreet(t, side, "    hold_overlap: true\n", "limits: { repair_rounds: 0 }\n", "one")
		s.files["B"] = "x.go"
		s.set("7", "open")
		c, err := s.load()
		if err != nil {
			t.Fatal(err)
		}
		forge, err := router.Forge(ports.Env{Config: c, Route: c.Routes[0], Data: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		where, _, _ := forge.Remote("a/one")
		book, err := ledger.Open(filepath.Join(s.data, c.Folder(0)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := book.Opened(ledger.Request{Repo: "a/one", ID: "7", Where: ledger.Print(where), Ticket: "A", URL: "https://forge.example/7", Files: []string{"x.go"}}); err != nil {
			t.Fatal(err)
		}
		s.ticket("one", "B")
		s.ticket("one", "C")
		s.watch(time.Hour)
		s.begins(2, "of the planner")
		s.recorded("job.waiting", "B")
		s.nothing("before the merge")
		if n := s.records("job.waiting", "B"); n != 1 || s.records("job.failed", "B") != 0 {
			t.Errorf("the log says %d times that the ticket waits, and %d times that it failed", n, s.records("job.failed", "B"))
		}
		s.set("7", "merged")
		s.recorded("job.failed", "B") // it went on to its copy of the repo, which this forge does not have
		if s.now("C") != 1 {
			t.Error("the third job has ended")
		}
		s.nothing("because it kept its plan, and a ticket that failed has had its try")
	})
}

func TestARoundOfWaitingTicketsEnds(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		s := newStreet(t, side, "", "", "one", "two")
		s.ticket("one", "A")
		s.labelled("one", "B", "after:A")
		s.labelled("one", "C", "after:A")
		if !side { // the next project must not wait for them either
			s.ticket("two", "Z")
		}
		s.watch(time.Hour)
		s.starts("A", "first")
		s.more(4, "while A works")
		s.free("A")
		if !side {
			s.starts("Z", "in the turn of the next project")
			s.free("Z")
		}
		s.roundEnds("although all that is left waits")
		was := s.questions()
		s.nothing("after the end of the round")
		if now := s.questions(); now != was {
			t.Errorf("%d questions after the end of the round", now-was)
		}
	})
}

func TestWaitingTicketsTakeNoPlace(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		s := newStreet(t, side, "", "limits: { parallel: 2, usd_per_day: none }\n", "one")
		s.ticket("one", "A")
		s.labelled("one", "B", "after:A")
		s.watch(tick)
		s.starts("A", "first")
		s.more(2, "while a place is free")
		s.ticket("one", "C")
		s.starts("C", "beside a ticket that waits")
		s.ticket("one", "D")
		s.nothing("while both places are taken")
		s.free("C")
		s.starts("D", "before any ticket that waited")
		s.free("D")
		s.more(2, "when a place is free again")
		if got := s.total(); got != 2 {
			t.Error(got, "jobs worked at the same time, want 2")
		}
	})

	t.Run("at the gate", func(t *testing.T) {
		quick(t)
		room := &spareRoom{}
		g := &gate{may: func() error { return nil }, places: func() int { return 2 }, spare: room}
		asks := func() bool { in, _ := g.start("B", true); return in }
		if !g.enter(t.Context()) || !asks() || asks() {
			t.Fatal("it does not get exactly the free place")
		}
		g.leaveFor(t.Context(), "B")
		done := g.want("C")
		if asks() {
			t.Error("it goes before a job that waits for the place")
		}
		done()
		room.turn(g, false)
		room.since = time.Time{}
		held, free, ok := room.try(t.Context())
		if !ok || !asks() || held.Err() != nil {
			t.Fatal("a question ends the test of a lesson")
		}
		if g.goesOn(); held.Err() == nil {
			t.Error("the ticket works now, and the test of a lesson keeps its place")
		}
		free()
	})

	t.Run("at the gate of several projects", func(t *testing.T) {
		s, gates, _ := rail(t, yardFile(nil, "limits: { parallel: 2, usd_per_day: none }\n", "one", "two"))
		asks := func(g *gate) bool { in, _ := g.start("B", true); return in }
		if in, _ := gates[1].tryFor("1"); !in || !asks(gates[0]) || asks(gates[0]) {
			t.Fatal("it does not get exactly the free place")
		}
		if !s.packed() {
			t.Error("two jobs do not fill two places")
		}
		gates[0].leaveFor(t.Context(), "B")
		done := gates[1].want("2")
		if asks(gates[0]) {
			t.Error("it goes before a job of another project")
		}
		done()
		s.lanes[1].held = true
		if gates[1].leaveFor(t.Context(), "1"); !asks(gates[0]) || asks(gates[0]) {
			t.Error("it does not leave the place that is held for another project")
		}
	})
}

func TestADrainAndAStopEndTheWaitForATicket(t *testing.T) {
	both(t, func(t *testing.T, side bool) {
		for _, order := range []string{"drain", "stop"} {
			t.Run(order, func(t *testing.T) {
				s := newStreet(t, side, "", "", "one")
				s.ticket("one", "A")
				s.labelled("one", "B", "after:A")
				code := s.watch(time.Hour)
				s.starts("A", "first")
				s.more(2, "while A works")
				if got := s.command(t.Context(), order); got != 0 {
					t.Fatalf("the %s ended with code %d", order, got)
				}
				s.merge() // now it could start
				s.nothing("after the " + order)
				s.free("A")
				if order == "drain" {
					if got := waittest.Receive(t, code, "the end of the run"); got != 0 {
						t.Error("the run ended with code", got)
					}
				} else {
					s.roundEnds("after the stop")
				}
				s.nothing("after the end of the round")
			})
		}
	})
}
