package autonomy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// A check of the plan without a passed entry is the reason why nothing merges alone, by its name.
func TestGreenNamesMissingCheck(t *testing.T) {
	t.Parallel()
	entry := func(name, result string) contract.Evidence { return contract.Evidence{Name: name, Result: result} }
	with := func(more ...contract.Evidence) []contract.Evidence {
		return append(slices.Clone(reviewedWell), more...)
	}
	checks := []string{"unit", "docs", "lint"}
	flaky := contract.Evidence{Name: "go: tests", Result: "skipped", Summary: "flaky: exit codes with the change 1, 0"}
	for name, c := range map[string]struct {
		ev     []contract.Evidence
		checks []string
		why    string
	}{
		"every check passed":         {with(entry("plan: unit", "passed"), entry("plan: docs", "passed"), entry("plan: lint", "passed")), checks, ""},
		"a plan without checks":      {with(), nil, ""},
		"the first missing one":      {with(entry("plan: unit", "passed")), checks, "plan: docs: no evidence"},
		"no entry at all":            {nil, checks, "plan: unit: no evidence"},
		"only the patch check":       {good[:1], checks, "plan: unit: no evidence"},
		"another check of that name": {with(entry("unit", "passed"), entry("go: unit", "passed")), checks[:1], "plan: unit: no evidence"},
		"a check called review":      {with(), []string{"review"}, "plan: review: no evidence"},
		"a skipped check":            {with(entry("plan: unit", "skipped")), checks[:1], "plan: unit: skipped"},
		"a flaky test":               {with(flaky), nil, "go: tests: skipped"},
		"a flaky test beside passed": {with(entry("plan: unit", "passed"), flaky), checks[:1], "go: tests: skipped"},
		"a failed check":             {with(entry("plan: unit", "failed")), checks, "plan: unit: failed"},
	} {
		for _, level := range []string{"shadow", "auto", "auto_now"} {
			t.Run(name+" at "+level, func(t *testing.T) {
				var got Opened
				record := func(_, _ string, detail any) error {
					got = detail.(Opened)
					return nil
				}
				o := ports.Opened{Job: "J-1", Repo: "team/app", Request: ports.Request{ID: "1", Head: "h1"}, Evidence: c.ev, Checks: c.checks}
				if _, err := Open(record, "r", "", "code", level, nil, o, []byte(safe), nil); err != nil {
					t.Fatal(err)
				}
				if got.Why != c.why || got.Green != (c.why == "") {
					t.Errorf("green %t, why %q, want %q", got.Green, got.Why, c.why)
				}
			})
		}
	}
}

// The name is in the audit log, and the request stays open although nothing else speaks against it.
func TestAMissingCheckIsNotMerged(t *testing.T) {
	t.Parallel()
	w := atOnce(t)
	open := func(id string, ev []contract.Evidence) {
		t.Helper()
		w.forge.state[id] = &ports.RequestState{State: "open", Head: "h" + id, CI: "passed", Checks: []string{"build"}}
		o := ports.Opened{Job: "J-" + id, Repo: "team/app", Request: ports.Request{ID: id, Head: "h" + id}, Evidence: ev, Checks: []string{"unit"}}
		if _, err := Open(w.record, RouteID(w.conf, w.route), Server(w.conf, w.route), "code", "auto_now", w.prot, o, []byte(safe), nil); err != nil {
			t.Fatal(err)
		}
		if err := w.record("job.opened", "J-"+id, nil); err != nil {
			t.Fatal(err)
		}
	}
	open("1", reviewedWell)
	if w.merges("1") {
		t.Error("merged without the check of the plan")
	}
	recs, err := w.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	var d Opened
	if err := json.Unmarshal(recs[0].Detail, &d); err != nil || !strings.Contains(d.Why, "unit") {
		t.Errorf("the audit log does not name the check: %q %v", d.Why, err)
	}
	open("2", append(slices.Clone(reviewedWell), contract.Evidence{Name: "plan: unit", Result: "passed"}))
	if !w.merges("2") {
		t.Error("control: every check passed, and it did not merge:", w.held())
	}
}

// A test that passed and failed for the same code keeps the factory from merging alone. When it only
// passed, the same request merges.
func TestAFlakyTestIsNotMerged(t *testing.T) {
	t.Parallel()
	for result, merges := range map[string]bool{"skipped": false, "passed": true} {
		w := atOnce(t)
		id := w.open("code", append(slices.Clone(reviewedWell), contract.Evidence{Name: "go: tests", Result: result, Summary: "flaky: exit codes with the change 1, 0"}), safe)
		w.forge.state[id].Checks = []string{"build"}
		if w.merges(id) != merges {
			t.Errorf("%s: merged %t, want %t", result, !merges, merges)
		}
		if why := w.held(); !merges && !strings.Contains(why, "go: tests: skipped") {
			t.Errorf("the reason does not name the test: %q", why)
		}
	}
}
