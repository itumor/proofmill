package results

import (
	"strings"
	"testing"
	"time"
)

func TestSolvedTicketCountsAsClosed(t *testing.T) {
	now := begin.Add(time.Hour)
	const end = `job.solved {"result":{"state":"solved","reason":"a-app-2 solved it already: ` + url + `"}}`
	j := one(t, cfg, now, start, plan, `solved {"result":"proof"}`, end)
	if j.Outcome != Closed || j.Needs() || j.Next != "" || !strings.Contains(j.Note, "a-app-2 solved it already") || len(j.Requests) != 0 {
		t.Errorf("%s %q, next %q", j.Outcome, j.Note, j.Next)
	}
	if j := one(t, cfg, now, start, plan, end, start, allowed); j.Outcome != Running || j.Note != "" { // somebody opened it again
		t.Errorf("%s %q", j.Outcome, j.Note)
	}
}
