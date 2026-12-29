package autonomy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

var reviewedWell = append(slices.Clone(good), contract.Evidence{Name: "review", Result: "passed", Summary: "second-model: approve, 0 findings"})

// atOnce is a world whose project merges at once, with a last question that agrees.
func atOnce(t *testing.T) *world {
	w := newWorld(t, "auto_now")
	w.route.To.Connection, w.route.To.Repos = "forge", []string{"team/app"}
	w.now = func(context.Context, *Unit) ([]string, string, error) { return []string{"asked again"}, "", nil }
	return w
}

func (w *world) ready(diff string) string {
	id := w.open("code", reviewedWell, diff)
	w.forge.state[id].Checks = []string{"build", "test"}
	return id
}

func (w *world) held() (why string) {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, u := range Replay(recs, false).Units {
		why = u.Held
	}
	return why
}

func TestMergesAtOnce(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	id := w.ready(safe)
	if !w.merges(id) {
		t.Fatal("control: nothing speaks against it, and it did not merge:", w.held())
	}
	recs, _ := w.log.Records()
	i := slices.IndexFunc(recs, func(r auditRecord) bool { return r.Action == "autonomy.merging" })
	for _, s := range []string{"second-model: approve", "asked again", "class code is not protected", "commit h1"} {
		if !strings.Contains(string(recs[i].Detail), s) {
			t.Errorf("the record of the merge does not say %q: %s", s, recs[i].Detail)
		}
	}
}

func TestWhatStopsAMergeAtOnce(t *testing.T) {
	diff := func(name, line string) string {
		return "diff --git a/" + name + " b/" + name + "\n--- a/" + name + "\n+++ b/" + name + "\n@@ -1 +1 @@\n-old\n+" + line + "\n"
	}
	for name, c := range map[string]struct {
		diff string
		do   func(w *world, st *ports.RequestState)
		why  string // "" for a request that waits for a person from the start
	}{
		"a push after the review": {safe, func(_ *world, st *ports.RequestState) { st.Head = "other" }, "pushed"},
		"asked for changes":       {safe, func(_ *world, st *ports.RequestState) { st.Against = []string{"rita"} }, "rita asked for changes"},
		"a conflict":              {safe, func(_ *world, st *ports.RequestState) { st.Conflict = true }, "conflict"},
		"no CI":                   {safe, func(_ *world, st *ports.RequestState) { st.CI, st.Checks = "none", nil }, "no CI"},
		"CI runs":                 {safe, func(_ *world, st *ports.RequestState) { st.CI = "pending" }, "not finished"},
		"CI failed":               {safe, func(_ *world, st *ports.RequestState) { st.CI = "failed" }, "failed"},
		"CI without names":        {safe, func(_ *world, st *ports.RequestState) { st.Checks = nil }, "does not name"},
		"the policy says no": {safe, func(w *world, _ *ports.RequestState) {
			w.may = func(string, string) ports.Decision { return ports.Decision{Reason: "freeze"} }
		}, "freeze"},
		"the last question says no": {safe, func(w *world, _ *ports.RequestState) {
			w.now = func(context.Context, *Unit) ([]string, string, error) { return nil, "an outsider", nil }
		}, "an outsider"},
		"nobody can ask":           {safe, func(w *world, _ *ports.RequestState) { w.now = nil }, "nobody can check"},
		"a check may come late":    {safe, func(w *world, _ *ports.RequestState) { w.quiet = time.Hour }, "may still appear"},
		"the CI file":              {diff(".github/workflows/ci.yml", "x"), nil, ""},
		"the policy file":          {diff("policy.yaml", "x"), nil, ""},
		"the settings":             {diff("factory.yaml", "x"), nil, ""},
		"access rights in code":    {diff("main.go", "aws_iam_role"), nil, ""},
		"deletes data in code":     {diff("main.go", "DROP TABLE users"), nil, ""},
		"a file nobody can place":  {diff("values.yaml", "x"), nil, ""},
		"the switch is turned off": {safe, func(w *world, _ *ports.RequestState) { w.route.Autonomy = "propose" }, ""},
		"a class is now protected": {safe, func(w *world, _ *ports.RequestState) { w.prot = append(w.prot, "code") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := atOnce(t)
			id := w.ready(c.diff)
			if c.do != nil {
				c.do(w, w.forge.state[id])
			}
			if w.merges(id) {
				t.Fatal("it merged")
			}
			if got := w.held(); !strings.Contains(got, c.why) || c.why == "" && got != "" {
				t.Errorf("the log says %q, want %q", got, c.why)
			}
		})
	}
	for name, ev := range map[string][]contract.Evidence{"no review": good, "review skipped": append(slices.Clone(good), contract.Evidence{Name: "review", Result: "skipped"}),
		"a check of the ticket is called review": append(slices.Clone(good), contract.Evidence{Name: "plan: review", Result: "passed"}),
		"a check was skipped":                    append(slices.Clone(reviewedWell), contract.Evidence{Name: "lint", Result: "skipped"})} {
		w := atOnce(t)
		id := w.open("code", ev, safe)
		w.forge.state[id].Checks = []string{"build"}
		if w.merges(id) || w.held() == "" {
			t.Errorf("%s: merged %v, held %q", name, w.forge.merged, w.held())
		}
	}
	w := atOnce(t)
	first := w.open("code", reviewedWell, safe, safe)
	for _, st := range w.forge.state {
		st.Checks = []string{"build"}
	}
	if w.merges(first) || !strings.Contains(w.held(), "2 requests") {
		t.Error("a job with two requests:", w.held())
	}
}

// A check that was there and is gone proves nothing, also when the others pass.
func TestACheckThatVanished(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	id := w.ready(safe)
	w.forge.state[id].CI = "pending"
	w.sweep()
	w.forge.state[id].CI, w.forge.state[id].Checks = "passed", []string{"build"}
	if w.merges(id) || !strings.Contains(w.held(), "gone that was there before: test") {
		t.Fatal(w.held())
	}
	w.forge.state[id].Checks = []string{"test", "build"}
	if !w.merges(id) {
		t.Error("control: it is back, and the request does not merge:", w.held())
	}
}

func TestAFailureTurnsItOff(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	first := w.ready(safe)
	if !w.merges(first) {
		t.Fatal(w.held())
	}
	second := w.ready(safe)
	if w.merges(second) || !strings.Contains(w.held(), "has not finished after the merge of J-1") {
		t.Fatal("a second merge before the CI of the first one ended:", w.held())
	}
	follow := func(state string) {
		t.Helper()
		s := Sweeper{Read: w.log.Records, Record: w.record, Config: w.conf, Route: w.route}
		if _, err := s.Follow(t.Context(), func(context.Context, string, string) (string, string, error) { return state, "https://ci", nil }); err != nil {
			t.Fatal(err)
		}
	}
	follow("pending")
	follow("none") // too early to say that no CI will come
	if w.merges(second) {
		t.Fatal("merged while nobody knows how the first one went")
	}
	follow("failed")
	if w.merges(second) || !strings.Contains(w.held(), "until an admin turns it on again") {
		t.Fatal("merged after a failure:", w.held())
	}
	w.conf.Models = map[string]config.Model{"writer": {Model: "another"}} // no other setting turns it on again
	recs, _ := w.log.Records()
	if Replay(recs, false).Locked(RouteID(w.conf, w.route)) == nil {
		t.Error("another model turned it on again")
	}
	w.conf.Models = nil
	elsewhere := w.route
	elsewhere.To.Repos = []string{"team/other"}
	if Replay(recs, false).Locked(RouteID(w.conf, elsewhere)) != nil {
		t.Error("another project is off too")
	}
	if err := TurnOn(w.record, RouteID(w.conf, w.route)); err != nil {
		t.Fatal(err)
	}
	if !w.merges(second) {
		t.Error("control: an admin turned it on, and it does not merge:", w.held())
	}
	recs, _ = w.log.Records()
	if err := Revert(recs, w.record, "J-2", false); err != nil {
		t.Fatal(err)
	}
	follow("passed")
	third := w.ready(safe)
	if w.merges(third) || !strings.Contains(w.held(), "J-2 was taken back") {
		t.Error("merged after a revert:", w.held())
	}
}

func TestAnUnansweredQuestionHolds(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	id := w.ready(safe)
	w.now = func(context.Context, *Unit) ([]string, string, error) { return nil, "", errors.New("503") }
	s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot, Now: w.now}
	if _, err := s.Sweep(t.Context()); err == nil || len(w.forge.merged) != 0 || !strings.Contains(w.held(), "503") {
		t.Error(id, err, w.held())
	}
}

// A connection can break in the middle of a merge. Until the forge has said how it ended, nothing else merges.
func TestAnUnclearMergeHoldsTheOthers(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	first, second := w.ready(safe), w.ready(safe)
	w.forge.state[first].CI = "pending"
	if err := w.record("autonomy.merging", "J-1", event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: first, Head: "h" + first}); err != nil {
		t.Fatal(err)
	}
	if w.merges(second) || !strings.Contains(w.held(), "nobody knows yet whether the merge of J-1 worked") {
		t.Fatal(w.held())
	}
	w.forge.state[first].State = "closed"
	if !w.merges(second) {
		t.Error("control: the first one is closed, and the second does not merge:", w.held())
	}
}

// A slow job can fail after the CI looked good, and one question without an answer hides no other failure.
func TestALateFailureTurnsItOff(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	if !w.merges(w.ready(safe)) {
		t.Fatal(w.held())
	}
	follow := func(s Sweeper, answers map[string]string) error {
		t.Helper()
		s.Read, s.Record, s.Config, s.Route = w.log.Records, w.record, w.conf, w.route
		_, err := s.Follow(t.Context(), func(_ context.Context, _, id string) (string, string, error) {
			if answers[id] == "" {
				return "", "", errors.New("503")
			}
			return answers[id], "https://ci", nil
		})
		return err
	}
	main := func(i int) string {
		recs, err := w.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		return Replay(recs, false).Units[i].Main
	}
	if err := follow(Sweeper{Quiet: time.Hour}, map[string]string{"1": "passed"}); err != nil || main(0) != "" {
		t.Error("the first job that passed ended the wait for the others:", err)
	}
	if err := follow(Sweeper{}, map[string]string{"1": "passed"}); err != nil || main(0) != "passed" {
		t.Fatal(main(0), err)
	}
	if !w.merges(w.ready(safe)) {
		t.Fatal(w.held())
	}
	if err := follow(Sweeper{}, map[string]string{"2": "failed"}); err == nil || main(1) != "failed" {
		t.Error("an unanswered question hid a failure:", main(1), err)
	}
	if err := TurnOn(w.record, RouteID(w.conf, w.route)); err != nil {
		t.Fatal(err)
	}
	if err := follow(Sweeper{}, map[string]string{"1": "failed", "2": "failed"}); err != nil || main(0) != "failed" {
		t.Error("a late failure:", main(0), err)
	}
	recs, _ := w.log.Records()
	again := w.route
	again.To.Connection, again.To.Repos = "renamed", []string{"Team/App"}
	if Replay(recs, false).Locked(RouteID(w.conf, again)) == nil {
		t.Error("another spelling of the repo merges at once although it is off")
	}
}
