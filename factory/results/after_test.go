package results

import (
	"strings"
	"testing"
	"time"
)

func TestAfterWaitIsShown(t *testing.T) {
	const wait = `job.waiting {"result":{"state":"waiting","reason":"waits for a-app-2"},"after":true}`
	now := begin.Add(time.Hour)
	for name, lines := range map[string][]string{
		"at once":                       {wait},
		"with a plan of an earlier run": {start, plan, `approval.wanted {}`, `job.waiting {"result":{"reason":"a person decides"}}`, wait},
		"after an approval":             {start, plan, `approval.answer {"approve":true,"by":"ann"}`, wait},
	} {
		j := one(t, cfg, now, lines...)
		if j.Outcome != Waiting || j.Reason != "waits for a-app-2" || j.Step != atStart {
			t.Errorf("%s: %s %q at %s", name, j.Outcome, j.Reason, j.Step)
		}
		if !strings.Contains(j.Next, "Merge the request of a-app-2") || strings.Contains(j.Next, "approve") {
			t.Errorf("%s: next %q", name, j.Next)
		}
	}
	j := one(t, cfg, now, `job.refused {"result":{"state":"refused","reason":"refused: a-app-1 and a-app-2 wait for each other"},"after":true}`)
	if j.Outcome != Stopped || !strings.Contains(j.Reason, "a-app-1 and a-app-2") || !strings.Contains(j.Next, "correct or take away the label") {
		t.Errorf("%s %q", j.Outcome, j.Reason)
	}
	if j := one(t, cfg, now, wait, start); j.Outcome != Running || j.Reason != "" { // the wait is over
		t.Errorf("%s %q", j.Outcome, j.Reason)
	}
}
