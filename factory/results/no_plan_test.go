package results

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestNoPlanCause(t *testing.T) {
	const none = "refused: no plan is possible: "
	run := func(reason string, before ...string) *Job {
		b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
		return one(t, cfg, begin.Add(time.Hour), append(append([]string{start}, before...), "job.refused "+string(b))...)
	}
	for _, reason := range []string{
		none + "the code that the ticket names is not in the repo",
		none + "the file main.go was not found",
		none + "timeout, 401 Unauthorized and exit code 137",
		none + "[text withheld: it contains a AWS key]",
		"stopped: this run used 6.06 of 5.00 US dollars (usd_per_run); " + none + "not found",
	} {
		if j := run(reason); j.Cause != noPlan || j.Outcome != Stopped || j.Reason != reason || j.Next != noPlan.Next {
			t.Errorf("%q: %+v", reason, j)
		}
	}
	if named(noPlan) != "no plan" || causes["no plan"] != nil || !slices.Contains(Groups, noPlan.Group) {
		t.Errorf("%q %+v", named(noPlan), noPlan)
	}
	// The output of a check may hold the same words.
	if j := run(`refused: check "test" failed with exit code 1: `+none+"x", plan, allowed); j.Cause != causes["check"] {
		t.Errorf("a check: %+v", j.Cause)
	}
}
