package results

import (
	"strings"
	"testing"
	"time"
)

func TestOrchestrateWaitNeedsNoPerson(t *testing.T) {
	const reason = "waits for a-app-2: both change page.html (orchestrate)"
	now := begin.Add(time.Hour)
	wait := func(reason string) string {
		return `job.waiting {"result":{"state":"waiting","reason":"` + reason + `"}}`
	}
	for name, lines := range map[string][]string{
		"at once":           {start, plan, wait(reason)},
		"after an approval": {start, plan, `approval.wanted {}`, `job.waiting {"result":{"reason":"a person decides"}}`, `approval.answer {"approve":true,"by":"ann"}`, start, wait(reason)},
	} {
		j := one(t, cfg, now, lines...)
		if j.Outcome != Waiting || j.Reason != reason || j.Step != atBuild || !strings.Contains(j.Note, "nobody has to do anything") {
			t.Errorf("%s: %s %q at %s, %q", name, j.Outcome, j.Reason, j.Step, j.Note)
		}
		if j.Needs() || j.Next != "" || len(Need([]*Job{j}, now, Recent)) > 0 {
			t.Errorf("%s: a person is asked: %q", name, j.Next)
		}
	}

	const label = "waits for a-app-2: label after:a-app-2, which failed, and only its merge ends this, so a person has to look (orchestrate)"
	j := one(t, cfg, now, start, plan, wait(label))
	if !j.Needs() || !strings.Contains(j.Next, "after: label") || strings.Contains(j.Next, "approve") {
		t.Errorf("nobody is told: %q", j.Next)
	}

	if j := one(t, cfg, now, start, plan, wait(reason), start, allowed); j.Outcome != Running || j.Note != "" {
		t.Errorf("started: %s %q", j.Outcome, j.Note)
	}
	// A plan that was only too old is no repair, and one that did not work is.
	for detail, how := range map[string]string{`{"outdated":true}`: First, `{"plan":1}`: Repaired} {
		if j := one(t, cfg, now, start, plan, "replan "+detail, plan, allowed, passed, opened); j.How != how {
			t.Errorf("%s: %s", detail, j.How)
		}
	}
}
