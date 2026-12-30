package autonomy

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

const repairTicket = "https://forge.example/team/app/issues/9"

// While the main branch is broken, only the job for the ticket that the factory wrote may repair it.
func TestOnlyTheRepairMergesIntoABrokenBranch(t *testing.T) {
	t.Parallel()
	const lock = "merging without a person is off for this project"
	ticket := func(w *world, repo string) {
		w.must("main.ticket", "J-1", map[string]string{"repo": repo, "url": repairTicket})
	}
	plan := func(w *world, address string) {
		w.must("plan", "J-2", map[string]any{"ticket": map[string]string{"url": address}})
	}
	for name, c := range map[string]struct {
		before func(*world)
		merges bool
	}{
		"the repair":                  {func(w *world) { ticket(w, "team/app"); plan(w, repairTicket) }, true},
		"another ticket":              {func(w *world) { ticket(w, "team/app"); plan(w, repairTicket+"1") }, false},
		"a ticket without an address": {func(w *world) { w.must("main.ticket", "J-1", map[string]string{"repo": "team/app"}); plan(w, "") }, false},
		"a repair of another repo":    {func(w *world) { ticket(w, "team/other"); plan(w, repairTicket) }, false},
		"no ticket of the factory":    {func(w *world) { plan(w, repairTicket) }, false},
		"not in auto mode": {func(w *world) {
			ticket(w, "team/app")
			plan(w, repairTicket)
			w.route.AutoMode, w.conf.Routes[0].AutoMode = false, false
		}, false},
		"a change was taken back too": {func(w *world) {
			ticket(w, "team/app")
			plan(w, repairTicket)
			if err := TurnOff(w.conf, nil, w.record, "J-1", "reverted team/app#1", w.route, "it was taken back"); err != nil {
				w.t.Fatal(err)
			}
		}, false},
		"an earlier repair broke it": {func(w *world) {
			ticket(w, "team/app")
			plan(w, repairTicket)
			w.must("plan", "J-0", map[string]any{"ticket": map[string]string{"url": repairTicket}})
			if err := TurnOff(w.conf, nil, w.record, "J-0", "main team/app 0", w.route, "it broke again"); err != nil {
				w.t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := atOnce(t)
			w.route.AutoMode = true
			w.conf.Routes = []config.Route{w.route}
			if !w.merges(w.ready(safe)) {
				t.Fatal(w.held())
			}
			w.must("autonomy.main", "J-1", event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: "1", CI: "failed"})
			if err := TurnOff(w.conf, nil, w.record, "J-1", "main team/app 1", w.route, "it broke"); err != nil {
				t.Fatal(err)
			}
			c.before(w)
			if got := w.merges(w.ready(safe)); got != c.merges || !got && !strings.Contains(w.held(), lock) {
				t.Errorf("merged %v, held: %s", got, w.held())
			}
			if other := w.ready(safe); w.merges(other) {
				t.Error("another request was merged into the broken branch")
			}
		})
	}
	t.Run("a repair without a review", func(t *testing.T) {
		w := atOnce(t)
		w.route.AutoMode = true
		w.conf.Routes = []config.Route{w.route}
		if err := TurnOff(w.conf, nil, w.record, "J-0", "main team/app 1", w.route, "it broke"); err != nil {
			t.Fatal(err)
		}
		w.must("main.ticket", "J-0", map[string]string{"repo": "team/app", "url": repairTicket})
		w.must("plan", "J-1", map[string]any{"ticket": map[string]string{"url": repairTicket}})
		id := w.open("code", []contract.Evidence{good[0], good[1]}, safe)
		w.forge.state[id].Checks = []string{"build"}
		if w.merges(id) || !strings.Contains(w.held(), "no second model reviewed") {
			t.Error("merged without a review:", w.held())
		}
	})
}

func (w *world) must(action, job string, detail any) {
	w.t.Helper()
	if err := w.record(action, job, detail); err != nil {
		w.t.Fatal(err)
	}
}
