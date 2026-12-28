package autonomy

import (
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
)

// The writer earned the trust, and then somebody else writes. The author of an external engine gets
// requests merged alone from the first day on.
func TestAttackTrustOfAnotherWriter(t *testing.T) {
	w := newWorld(t, "auto")
	w.agree(Needed)
	w.practise()
	other := w.route
	w.route.To.Repos = []string{"team/other"}
	if id := w.open("code", good, safe); w.merges(id) {
		t.Fatal("control: another repo has the trust of this one")
	}
	w.route = other
	w.route.Engine = "exec:./other-factory"
	if id := w.open("code", good, safe); w.merges(id) {
		t.Error("ATTACK: the first request of a new external engine merged alone, with the trust that another writer earned")
	}
}

// The same holds for another pack or another model.
func TestAnotherPackOrModelStartsAgain(t *testing.T) {
	for _, change := range []func(*world){
		func(w *world) { w.route.Pack = []string{"go"} },
		func(w *world) { w.conf.Models = map[string]config.Model{"writer": {Model: "other"}} },
	} {
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		if id := w.open("code", good, safe); !w.merges(id) {
			t.Fatal("control: the trust was not earned")
		}
		change(w)
		if id := w.open("code", good, safe); w.merges(id) {
			t.Error("another writer has the trust of the first one")
		}
	}
}

// A forge or tracker that answers with nonsense must not bring the 20 right decisions closer.
func TestAttackCountedTwice(t *testing.T) {
	w := newWorld(t, "auto")
	set := func(id, state, head, ci string) {
		s := w.forge.state[id]
		s.State, s.Head, s.CI = state, head, ci
		w.sweep()
	}
	// One request that is merged, opened and merged again counts once.
	id := w.open("code", good, safe)
	for range 5 {
		set(id, "open", "h"+id, "passed")
		set(id, "merged", "h"+id, "passed")
	}
	if n := w.trust().Streak; n != 1 {
		t.Error("control and attack: one request counts", n)
	}
	// Merged before a decision, without CI, with a head that somebody changed.
	id = w.open("code", good, safe)
	set(id, "merged", "h"+id, "passed")
	id = w.open("code", good, safe)
	set(id, "open", "h"+id, "none")
	set(id, "merged", "h"+id, "passed")
	if n := w.trust().Streak; n != 1 {
		t.Error("a request without a decision counts:", n)
	}
	id = w.open("code", good, safe)
	set(id, "open", "h"+id, "passed")
	set(id, "merged", "other", "passed")
	if n := w.trust().Streak; n != 0 {
		t.Error("a changed request is no right decision:", n)
	}
}
