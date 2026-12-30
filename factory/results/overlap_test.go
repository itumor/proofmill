package results

import (
	"strings"
	"testing"
	"time"
)

func TestOverlapWaits(t *testing.T) {
	const reason = "the open request " + url + " of a-app-2 changes files of this plan, so the job waits until it is merged or closed (hold_overlap)"
	lines := []string{start, plan, allowed, `job.waiting {"result":{"reason":"` + reason + `"}}`}
	j := one(t, cfg, begin.Add(time.Hour), lines...)
	if j.Outcome != Waiting || j.Reason != reason || j.Link != url {
		t.Errorf("%s, %q, link %q", j.Outcome, j.Reason, j.Link)
	}
	if !strings.Contains(j.Next, "Merge or close the request") || strings.Contains(j.Next, "approve") {
		t.Errorf("next: %q", j.Next)
	}
	// The request was merged, and a later run starts the job.
	if j := one(t, cfg, begin.Add(time.Hour), append(lines, start, allowed)...); j.Outcome != Running || j.Link != "" {
		t.Errorf("started: %s, link %q", j.Outcome, j.Link)
	}
}
