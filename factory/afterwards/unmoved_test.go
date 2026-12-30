package afterwards

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/ports"
)

// unmoved is a scene whose request is merged while the ticket still has the label of the start.
func unmoved(t *testing.T) *scene {
	t.Helper()
	x := newScene(t, "acme/app")
	x.issue().Labels = []string{"factory", "bug"}
	x.merge(x.urls[0])
	return x
}

func TestAMergeBeforeTheLabelMoved(t *testing.T) {
	x := unmoved(t)
	x.must()
	x.must()
	x.want("merged ticket.closed", "closed", 1)
	if i := x.issue(); !slices.Equal(i.Labels, []string{"bug", "proofmill-done"}) {
		t.Error(i.Labels)
	}

	// The orchestrator may still be about to move it.
	x = unmoved(t)
	settle = time.Hour
	x.must()
	x.want("merged", "open", 0)
	settle = 0
	x.must()
	x.want("merged ticket.closed", "closed", 1)

	// Control: a person gave it another status.
	x = unmoved(t)
	x.issue().Labels = []string{"blocked", "bug"}
	x.must()
	x.want("merged ticket.kept", "open", 0)
}

func TestARunningJobKeepsTheTicketOpen(t *testing.T) {
	for _, label := range []string{"factory", "proofmill-review", "blocked"} {
		x := unmoved(t)
		x.issue().Labels = []string{label, "bug"}
		x.add("gate.start", ports.Decision{Allow: true})
		x.must()
		x.must()
		x.want("merged", "open", 0) // and no "ticket.kept", which is for good
	}

	// The run ends with a request of its own, and that one is merged too.
	x := unmoved(t)
	x.add("gate.start", ports.Decision{Allow: true})
	x.must()
	next := x.request("acme/app", "more")
	x.add("job.opened", obj{"result": obj{"requests": []string{next}}})
	x.merge(next)
	x.must()
	x.want("merged merged ticket.closed", "closed", 1)
}

func TestANewerJobKeepsTheTicketOpen(t *testing.T) {
	for _, started := range []bool{true, false} { // a label can end a job before "gate.start"
		x := unmoved(t)
		if started {
			x.add("gate.start", ports.Decision{Allow: true})
		}
		x.add("job.refused", obj{"result": obj{"state": "refused", "reason": "refused: x"}})
		x.must()
		x.must()
		x.want("merged ticket.kept", "open", 0)
		recs, err := x.log.Records()
		if err != nil {
			t.Fatal(err)
		}
		if last := recs[len(recs)-1]; last.Action != "ticket.kept" || !strings.Contains(string(last.Detail), "somebody moved the ticket") {
			t.Errorf("%s %s", last.Action, last.Detail)
		}
	}
}
