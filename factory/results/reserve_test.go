package results

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/reserve"
)

// ending is the record of a job that ended in this state with this reason.
func ending(t *testing.T, state, reason string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"result": map[string]string{"state": state, "reason": reason}})
	if err != nil {
		t.Fatal(err)
	}
	return "job." + state + " " + string(b)
}

const theirs = `reservation.refused {"repo":"a/app","commit":"c0ffee","factory":"0123456789abcdef"}`

func TestATicketOfAnotherFactoryNeedsNobody(t *testing.T) {
	now := begin.Add(time.Hour)
	for name, lines := range map[string][]string{
		"it was first":     {theirs, ending(t, "waiting", (&reserve.Busy{}).Error())},
		"it took it over":  {start, plan, allowed, written, `reservation.lost {"repo":"a/app","commit":"c0ffee"}`, ending(t, "failed", (&reserve.Lost{}).Error())},
		"with more before": {start, plan, ending(t, "failed", "the request: "+(&reserve.Lost{}).Error())},
	} {
		j := one(t, cfg, now, lines...)
		if j.Outcome != Waiting || j.Needs() || j.Next != "" || j.Cause != nil || !strings.Contains(j.Note, "another factory has this ticket") {
			t.Errorf("%s: %+v", name, j)
		}
		if len(Need([]*Job{j}, now, Recent)) != 0 {
			t.Errorf("%s: it is among the jobs that need a person", name)
		}
	}
	j := one(t, cfg, now, theirs, ending(t, "waiting", (&reserve.Busy{}).Error()), start, plan, allowed, written, passed, opened)
	if j.Note == "another factory has this ticket, and nobody has to do anything here" || !j.Needs() {
		t.Errorf("after it got the ticket: %+v", j)
	}
}

func TestARefusedRefNeedsAPerson(t *testing.T) {
	now := begin.Add(time.Hour)
	for name, reason := range map[string]string{
		"a hook":       "the server does not accept the reservation of the ticket: exit status 1: remote: only maintainers may do this",
		"its own text": "the server does not accept the reservation of the ticket: remote: " + (&reserve.Lost{}).Error(),
	} {
		j := one(t, cfg, now, ending(t, "failed", reason))
		if j.Outcome != Stopped || !j.Needs() || j.Cause != notReserved || j.Reason != reason || !strings.Contains(j.Next, "refs/proofmill/tickets/") {
			t.Errorf("%s: %+v", name, j)
		}
		if strings.Contains(j.Note+j.Next+j.Cause.Text, "another factory") {
			t.Errorf("%s: it names another factory: %+v", name, j)
		}
	}
	if j := one(t, cfg, now, ending(t, "failed", "the reservation of the ticket cannot be read, so nothing is done for it: connection refused")); !j.Needs() || j.Outcome != Stopped || Elsewhere(j.Reason) {
		t.Errorf("a server that is away: %+v", j)
	}
	left := "another factory worked on this ticket before and left the request " + url + " , which is open. This one opens no second request, so a person has to look"
	if j := one(t, cfg, now, ending(t, "refused", left)); !j.Needs() || j.Cause != leftBehind {
		t.Errorf("what another factory left: %+v", j)
	}
}
