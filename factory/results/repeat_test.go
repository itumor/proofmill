package results

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestRepeatStopIsTheReason(t *testing.T) {
	const refused = `round {"repo":"a/app","round":0,"refused":"bad","evidence":[{}]}`
	const record = `repeat {"step":"checks","repo":"a/app","try":2,"earlier":1,"patch_sha256":"00"}`
	// What refused the patch follows, and its words must not choose another cause.
	for _, why := range []string{"", `; refused: check "test" failed with exit code 137: connection refused`, "; refused: the worker changed nothing"} {
		reason := "repeat_stop: try 2 made the same patch as try 1" + why
		b, err := json.Marshal(map[string]any{"result": map[string]string{"reason": reason}})
		if err != nil {
			t.Fatal(err)
		}
		j := one(t, cfg, begin.Add(time.Hour), start, plan, allowed, written, refused, written, refused, record, "job.failed "+string(b))
		if j.Outcome != Stopped || j.Reason != reason || j.Cause != repeat || j.Step != atChecks || j.Next != repeat.Next {
			t.Errorf("%s at %s, %q, %+v", j.Outcome, j.Step, j.Reason, j.Cause)
		}
	}
	if !slices.Contains(Groups, repeat.Group) || repeat.Text == "" || repeat.Next == "" {
		t.Errorf("%+v", repeat)
	}
	// Control: the same words in the output of a check are no repeat.
	b, _ := json.Marshal(map[string]any{"result": map[string]string{"reason": `refused: check "test" failed with exit code 1: repeat_stop: x`}})
	if j := one(t, cfg, begin.Add(time.Hour), start, plan, allowed, "job.refused "+string(b)); j.Cause != causes["check"] {
		t.Errorf("a check: %+v", j.Cause)
	}
}
