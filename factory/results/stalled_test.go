package results

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStalledCause(t *testing.T) {
	const silent = "the worker printed nothing for 5 minutes"
	const money = "stopped: this run used 6.06 of 5.00 US dollars (usd_per_run)"
	run := func(reason string, before ...string) *Cause {
		b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
		return one(t, cfg, begin.Add(time.Hour), append(append([]string{start, plan, allowed}, before...), "job.failed "+string(b))...).Cause
	}
	for _, reason := range []string{
		silent,
		silent + " (no try is left, 3 of 3 are used)",
		silent + "; the last call to the model failed: the model server answered with status 529: overloaded",
		money + "; " + silent,
		money + "; " + silent + " (no try is left, 3 of 3 are used)",
	} {
		if c := run(reason, `usage {"role":"writer","usage":{"usd":5}}`); c != stalled {
			t.Errorf("%q: %+v", reason, c)
		}
	}
	if stalled.Group != Trouble || !slices.Contains(Groups, stalled.Group) || !strings.Contains(stalled.Text, "stalled") || stalled.Next == "" {
		t.Errorf("%+v", stalled)
	}
	// The output of a check may hold the same words, and money that went into new tries stays money.
	if c := run(`refused: check "test" failed with exit code 1: ` + silent); c != causes["check"] {
		t.Errorf("a check: %+v", c)
	}
	if c := run(money, `recover {"step":"build","try":1,"cause":"`+silent+`"}`, written); c != causes["held money"] {
		t.Errorf("new tries: %+v", c)
	}
}
