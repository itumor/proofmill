package autonomy

import (
	"context"
	"encoding/json"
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
	if Replay(recs, false).Locked(w.conf, w.route) == nil {
		t.Error("another model turned it on again")
	}
	w.conf.Models = nil
	elsewhere := w.route
	elsewhere.To.Repos = []string{"team/other"}
	if Replay(recs, false).Locked(w.conf, elsewhere) != nil {
		t.Error("another project is off too")
	}
	if err := TurnOn(w.record, w.conf, w.route, ByAdmin); err != nil {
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
	w.conf.Connections = map[string]config.Connection{"forge": {Type: "gitea", URL: "https://Git.example.com:443/"}, "renamed": {Type: "gitea", URL: "https://git.example.com"}}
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
	if err := TurnOn(w.record, w.conf, w.route, ByAdmin); err != nil {
		t.Fatal(err)
	}
	if err := follow(Sweeper{}, map[string]string{"1": "failed", "2": "failed"}); err != nil || main(0) != "failed" {
		t.Error("a late failure:", main(0), err)
	}
	recs, _ := w.log.Records()
	again := w.route
	again.To.Connection, again.To.Repos = "renamed", []string{"Team/App"}
	if Replay(recs, false).Locked(w.conf, again) == nil {
		t.Error("another spelling of the repo merges at once although it is off")
	}
}

// mainIs tells the factory what the CI of the main branch says, and returns the requests it asked for.
func (w *world) mainIs(r config.Route, state string) (asked []string) {
	w.t.Helper()
	s := Sweeper{Read: w.log.Records, Record: w.record, Config: w.conf, Route: r}
	if _, err := s.Follow(w.t.Context(), func(_ context.Context, _, id string) (string, string, error) {
		asked = append(asked, id)
		return state, "https://ci", nil
	}); err != nil {
		w.t.Fatal(err)
	}
	return asked
}

func (w *world) locked(repos ...string) bool {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	r := w.route
	r.To.Repos = repos
	return Replay(recs, false).Locked(w.conf, r) != nil
}

// An admin decides about one failure. The same one does not come back, and another one of the same job does.
func TestAnotherFailureOfTheSameJob(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	if !w.merges(w.ready(safe)) {
		t.Fatal(w.held())
	}
	broken := func() {
		t.Helper()
		recs, err := w.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		if err := TurnOff(w.conf, recs, w.record, "J-1", "broken team/app", w.route, "the release is degraded"); err != nil {
			t.Fatal(err)
		}
	}
	broken()
	if !w.locked("team/app") {
		t.Fatal("control: a broken release turns nothing off")
	}
	if err := TurnOn(w.record, w.conf, w.route, ByAdmin); err != nil {
		t.Fatal(err)
	}
	broken()
	if w.locked("team/app") {
		t.Error("a second look at the same failure undid what the admin decided")
	}
	w.mainIs(w.route, "failed")
	if w.merges(w.ready(safe)) || !strings.Contains(w.held(), "the CI of the main branch failed") {
		t.Error("merged on a main branch that is known to be broken:", w.held())
	}
}

// done puts a merge of the factory at level auto into the log.
func (w *world) done(id string) {
	w.t.Helper()
	r := RouteID(w.conf, w.route)
	e := event{Route: r, Repo: "Team/App", ID: id, Head: "h", Merged: true}
	for _, x := range []struct {
		action string
		detail any
	}{{"autonomy.opened", Opened{Key: Key{r, "docs"}, Level: "auto", Repo: "Team/App", ID: id, Head: "h", Green: true}}, {"job.opened", nil}, {"autonomy.merging", e}, {"autonomy.outcome", e}} {
		if err := w.record(x.action, "D-"+id, x.detail); err != nil {
			w.t.Fatal(err)
		}
	}
}

func TestAMergeAtLevelAutoIsFollowedToo(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{"pending": "has not finished after the merge of D-90", "failed": "until an admin turns it on again", "passed": ""} {
		w := atOnce(t)
		w.done("90")
		id := w.ready(safe)
		if w.merges(id) {
			t.Fatal(state, "merged before anybody asked for the main branch")
		}
		w.mainIs(w.route, state)
		if got := w.merges(id); got != (want == "") || !got && !strings.Contains(w.held(), want) {
			t.Errorf("%s: merged %v, held %q", state, got, w.held())
		}
	}
}

// Of the merges from before the project merged at once, only the last one says how the main branch is.
func TestOldMergesAreNotFollowed(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-3 * Watched)
	merged := func(id, level string, at time.Time) *Unit {
		return &Unit{Opened: Opened{Key: Key{Route: `[{},"forge"]`}, Level: level, Repo: "team/app", ID: id}, Ours: true, Done: true, Merged: true, At: at}
	}
	s := State{Units: []*Unit{merged("1", "auto", old), merged("2", "auto_now", old.Add(time.Minute)), merged("3", "auto", old.Add(time.Hour)), merged("4", "auto", old.Add(time.Hour))}}
	s.Units[3].Server = "another.example.com"
	for i, want := range []bool{false, true, true, true} {
		if got := s.watched(s.Units[i]); got != want {
			t.Errorf("request %s: %v", s.Units[i].ID, got)
		}
	}
}

// A merge without a known end can belong to a route that has another model by now. Somebody has to ask for it.
func TestAnUnclearMergeOfAnOldRoute(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	w.conf.Models = map[string]config.Model{"writer": {Model: "old"}}
	first := w.ready(safe)
	if err := w.record("autonomy.merging", "J-1", event{Route: RouteID(w.conf, w.route), Repo: "team/app", ID: first, Head: "h" + first}); err != nil {
		t.Fatal(err)
	}
	w.conf.Models = nil
	second := w.ready(safe)
	if w.merges(second) || slices.Contains(w.forge.merged, first) {
		t.Fatal("merged:", w.forge.merged)
	}
	w.forge.state[first].State = "closed"
	w.sweep()
	if !w.merges(second) {
		t.Error("the first one is closed, and it still holds the second:", w.held())
	}
}

// One name of a repo on two servers is two repos, also when no address is known.
func TestOneNameOnTwoServers(t *testing.T) {
	t.Parallel()
	for name, all := range map[string]map[string]config.Connection{
		"by address": {"forge": {Type: "gitea", URL: "https://one.example.com"}, "mirror": {Type: "gitea", URL: "https://two.example.com"}},
		"by path":    {"forge": {Type: "gitea", URL: "https://example.com/one"}, "mirror": {Type: "gitea", URL: "https://example.com/two"}},
		"by name":    nil,
	} {
		w := atOnce(t)
		w.conf.Connections = all
		mirror := w.route
		mirror.To.Connection = "mirror"
		if !w.merges(w.ready(safe)) {
			t.Fatal(name, w.held())
		}
		if asked := w.mainIs(mirror, "passed"); asked != nil {
			t.Error(name, "the other server was asked for", asked)
		}
		if w.merges(w.ready(safe)) {
			t.Error(name, "merged while the CI of its own main branch is not finished")
		}
		w.mainIs(w.route, "failed")
		recs, _ := w.log.Records()
		if s := Replay(recs, false); s.Locked(w.conf, w.route) == nil || s.Locked(w.conf, mirror) != nil {
			t.Error(name, "off:", s.Off)
		}
		w.route = mirror
		if !w.merges(w.ready(safe)) {
			t.Error(name, "control: the other repo waits for this one:", w.held())
		}
	}
}

func TestOnlyTheNamedRepoIsOnAgain(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	both, one := w.route, w.route
	both.To.Repos, one.To.Repos = []string{"t/a", "t/b"}, []string{"T/A"}
	if err := TurnOff(w.conf, nil, w.record, "J-1", "main", both, "the main branch of t/b failed"); err != nil {
		t.Fatal(err)
	}
	if err := TurnOn(w.record, w.conf, one, ByAdmin); err != nil {
		t.Fatal(err)
	}
	if w.locked("t/a") || !w.locked("t/b") || !w.locked("t/a", "t/b") {
		t.Errorf("a %v, b %v, both %v", w.locked("t/a"), w.locked("t/b"), w.locked("t/a", "t/b"))
	}
	if err := TurnOn(w.record, w.conf, both, ByAdmin); err != nil || w.locked("t/a", "t/b") {
		t.Error("control: both are named, and one stays off", err)
	}
}

func TestAReviewAloneIsNoCheck(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	id := w.open("code", []contract.Evidence{reviewedWell[0], reviewedWell[2]}, safe)
	w.forge.state[id].Checks = []string{"build"}
	if w.merges(id) || !strings.Contains(w.held(), "no check ran") {
		t.Error("merged without any check of the factory:", w.held())
	}
}

// during runs then before its first answer about a request.
type during struct {
	*fake
	then func()
}

func (d *during) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	if f := d.then; f != nil {
		d.then = nil
		f()
	}
	return d.fake.State(ctx, repo, id)
}

// The same commit is opened again with a check that did not pass, while a sweep is under way.
func TestTheNewestEvidenceCounts(t *testing.T) {
	t.Parallel()
	for _, worse := range []bool{false, true} {
		w := atOnce(t)
		id := w.ready(safe)
		w.quiet = time.Hour // the first sweep only learns the checks
		w.sweep()
		f := &during{fake: w.forge}
		if worse {
			f.then = func() {
				ev := append(slices.Clone(reviewedWell), contract.Evidence{Name: "scan", Result: "skipped"})
				o := ports.Opened{Job: "J-" + id, Repo: "team/app", Request: ports.Request{ID: id, Head: "h1"}, Evidence: ev}
				if _, err := Open(w.record, RouteID(w.conf, w.route), "", "code", "auto_now", w.prot, o, []byte(safe), nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		s := Sweeper{Read: w.log.Records, Record: w.record, Forge: f, Config: w.conf, Route: w.route, Protected: w.prot, Now: w.now}
		if _, err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if merged := slices.Contains(w.forge.merged, id); merged == worse {
			t.Errorf("a check did not pass: %t, merged: %t, held %q", worse, merged, w.held())
		}
	}
}

// tryTo sweeps and wants the merge to fail aloud.
func (w *world) tryTo() {
	w.t.Helper()
	s := Sweeper{Read: w.log.Records, Record: w.record, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot, Now: w.now}
	if _, err := s.Sweep(w.t.Context()); err == nil {
		w.t.Error("the merge did not work, and nobody hears of it")
	}
}

// both runs a test at each level that merges, with a request that may merge.
func both(t *testing.T, f func(t *testing.T, w *world, id string)) {
	t.Run("auto", func(t *testing.T) {
		w := newWorld(t, "auto")
		w.agree(Needed)
		w.practise()
		f(t, w, w.open("code", good, safe))
	})
	t.Run("auto_now", func(t *testing.T) {
		w := atOnce(t)
		f(t, w, w.ready(safe))
	})
}

// A forge that is away says nothing about the request, so it is asked again, after all checks were read again.
func TestAnOutageIsNoRefusal(t *testing.T) {
	both(t, func(t *testing.T, w *world, id string) {
		w.forge.away = errors.New("503")
		for range tries + 1 {
			w.tryTo()
		}
		w.forge.away = nil
		w.forge.state[id].CI = "failed"
		if w.merges(id) {
			t.Fatal("the CI turned red during the outage, and it merged")
		}
		w.forge.state[id].CI = "passed"
		if !w.merges(id) {
			t.Error("the forge is back, everything passed, and it does not merge:", w.held())
		}
	})
}

// An outage between them neither hides refusals nor starts their count anew.
func TestRefusalsStillEndIt(t *testing.T) {
	both(t, func(t *testing.T, w *world, id string) {
		w.forge.refuse = true
		for range tries {
			w.forge.away = errors.New("503")
			w.tryTo()
			w.forge.away = nil
			w.tryTo()
		}
		w.forge.refuse = false
		if w.merges(id) {
			t.Error("the forge refused it three times, and it merged")
		}
	})
}

// later returns a sweep that sees the log so long after everything in it.
func (w *world) later(age time.Duration) (sweep func(), all func() State) {
	w.t.Helper()
	recs, err := w.log.Records()
	if err != nil {
		w.t.Fatal(err)
	}
	recs = slices.Clone(recs)
	for i := range recs {
		recs[i].At = time.Now().Add(-age).UTC().Format(time.RFC3339Nano)
	}
	s := Sweeper{Read: func() ([]auditRecord, error) { return recs, nil }, Forge: w.forge, Config: w.conf, Route: w.route, Protected: w.prot, Now: w.now,
		Record: func(action, job string, d any) error {
			b, _ := json.Marshal(d)
			recs = append(recs, auditRecord{Seq: len(recs) + 1, At: time.Now().UTC().Format(time.RFC3339Nano), Action: action, Job: job, Detail: b})
			return nil
		}}
	return func() {
		w.t.Helper()
		if _, err := s.Sweep(w.t.Context()); err != nil {
			w.t.Error(err)
		}
	}, func() State { return Replay(recs, false) }
}

// A person takes over when the first try without an answer is a day old, and the log says why. A merge that nobody
// can place is no agreement of a person, so it earns no trust.
func TestAnOutageHasAnEnd(t *testing.T) {
	both(t, func(t *testing.T, w *world, id string) {
		w.forge.away = errors.New("503")
		w.tryTo()
		w.forge.away = nil
		for _, over := range []bool{true, false} {
			age := patience - time.Minute
			if over {
				age = patience + time.Minute
			}
			w.forge.state[id].State = "open"
			sweep, all := w.later(age)
			u := func() *Unit { units := all().Units; return units[len(units)-1] }
			before := all().Trust[u().Key].Streak
			sweep()
			sweep()
			if merged := w.forge.state[id].State == "merged"; merged == over || u().Failed() != over || over && !strings.Contains(u().Held, "did not work for a day") {
				t.Errorf("after %s: merged %t, given up %t, %q", age, merged, u().Failed(), u().Held)
			}
			w.forge.state[id].State = "merged" // by whom, nobody knows
			sweep()
			if after := all().Trust[u().Key].Streak; after != before {
				t.Errorf("after %s: trust went from %d to %d", age, before, after)
			}
		}
	})
}

// The factory was off for longer than it tries again. The merge whose answer got lost still holds the others back
// until the forge has said how it ended.
func TestALostMergeHoldsTheOthersAfterADay(t *testing.T) {
	w := atOnce(t)
	first := w.ready(safe)
	w.forge.state[first].CI = "pending"
	second := w.ready(safe)
	w.forge.lost = true
	w.tryTo()
	w.forge.lost = false
	if w.forge.state[second].State != "merged" {
		t.Fatal("setup: the second one did not merge")
	}
	w.forge.state[first].CI = "passed"
	sweep, all := w.later(patience + time.Hour)
	sweep()
	if w.forge.state[first].State != "open" {
		t.Error("two merges, and nobody looked at the main branch between them:", all().Units[0].Held)
	}
	w.forge.state[second].State = "open" // the control: that merge did not happen, so a person has the second one
	sweep, _ = w.later(patience + time.Hour)
	sweep()
	sweep()
	if w.forge.state[first].State != "merged" {
		t.Error("the forge shows the second one open, and the first one still waits")
	}
}

// Somebody stopped the factory directly before a merge. That says nothing about the forge, so no time runs.
func TestAStopStartsNoClock(t *testing.T) {
	both(t, func(t *testing.T, w *world, id string) {
		w.forge.away = ports.NotAsked(errors.New("stopped"))
		for range tries {
			w.tryTo()
		}
		w.forge.away = nil
		sweep, all := w.later(3 * patience)
		sweep()
		if w.forge.state[id].State != "merged" {
			t.Error("the factory runs again, and it does not merge:", all().Units[0].Held)
		}
	})
}

// The factory held a merge back before the call, so there is nothing to wait for, and the others may merge.
func TestAMergeThatNeverBeganHoldsNobody(t *testing.T) {
	for name, c := range map[string]struct {
		before, away error
		free         bool
	}{
		"never asked":                     {nil, ports.NotAsked(errors.New("the CI is failed")), true},
		"no answer":                       {nil, errors.New("503"), false},
		"never asked after a lost answer": {errors.New("503"), ports.NotAsked(errors.New("the CI is failed")), false},
	} {
		w := atOnce(t)
		first := w.ready(safe)
		for _, w.forge.away = range []error{c.before, c.away} {
			if w.forge.away != nil {
				w.tryTo()
			}
		}
		w.forge.away = nil
		w.forge.state[first].CI = "failed"
		if second := w.ready(safe); w.merges(second) != c.free {
			t.Errorf("%s: the other one merged: %t, %s", name, !c.free, w.held())
		}
	}
}
