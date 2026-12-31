package afterwards

import (
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

// partScene is a scene whose plan leaves a part of the ticket.
func partScene(t *testing.T, repos ...string) *scene {
	t.Helper()
	x := newScene(t, repos...)
	var changes []contract.Change
	for _, repo := range repos {
		changes = append(changes, contract.Change{Repo: repo, Files: []string{"a"}})
	}
	x.add("plan", obj{"plan": contract.Plan{Scope: "the first step, closes #8", RiskClass: "code", Changes: changes, Remaining: "the second step for @team, see #9"},
		"ticket": contract.Ticket{Key: jobName, Title: "wrong sum", Body: "text", Author: "ann", URL: x.hub.URL + "/acme/app/issues/7", Labels: []string{"factory", "bug"}}})
	x.add("job.opened", obj{"result": obj{"state": "opened", "requests": x.urls}})
	return x
}

func (x *scene) comment() string { return x.hub.Comments["acme/app/7"][0]["body"].(string) }

func TestAPartLeavesTheTicketOpen(t *testing.T) {
	x := partScene(t, "acme/app", "acme/web")
	x.merge(x.urls[0])
	x.must()
	x.want("merged open", "open", 0)
	x.merge(x.urls[1])
	x.must()
	x.want("merged open merged ticket.parted", "open", 1)
	if got := x.issue().Labels; !slices.Equal(got, []string{"bug"}) {
		t.Error("a job could start again:", got)
	}
	text := strings.ReplaceAll(x.comment(), "\u200b", "")
	for _, want := range []string{jobName, "Done: the first step", "Left: the second step", x.urls[0], x.urls[1]} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing: %s", want, text)
		}
	}
	for _, bad := range []string{"#8", "#9", "@team"} {
		if strings.Contains(x.comment(), bad) {
			t.Errorf("%q is active: %s", bad, x.comment())
		}
	}
	calls := len(x.hub.Calls)
	x.must()
	x.want("merged open merged ticket.parted", "open", 1)
	if len(x.hub.Calls) != calls {
		t.Error("a finished job was asked about again:", x.hub.Calls[calls:])
	}

	// A revert finds the ticket open.
	revert := x.request("acme/app", "revert")
	x.add("revert", obj{"reverts": []Reverted{{Repo: "acme/app", URL: revert}}})
	x.merge(revert)
	x.must()
	x.want("merged open merged ticket.parted merged", "open", 1)

	x = partScene(t, "acme/app")
	x.env.Config.Routes[0].CloseTicket = new(bool)
	x.merge(x.urls[0])
	x.must()
	x.want("merged", "open", 0)

	x = partScene(t, "acme/app")
	x.merge(x.urls[0])
	x.issue().Body = "something else"
	x.must()
	x.want("merged ticket.kept", "open", 0)
}

func TestAPartIsToldOnceAfterARestart(t *testing.T) {
	// Cut off after the comment.
	x := partScene(t, "acme/app")
	x.merge(x.urls[0])
	x.hub.Refused = map[string]int{"DELETE /repos/acme/app/issues/7/labels/proofmill-review": 403}
	if err := x.look(Options{}); err == nil {
		t.Error("the refusal was not told")
	}
	x.want("merged ticket.failed", "open", 1)
	x.hub.Refused = nil
	x.must()
	x.must()
	x.want("merged ticket.failed ticket.parted", "open", 1)
	if got := x.issue().Labels; !slices.Equal(got, []string{"bug"}) {
		t.Error(got)
	}

	// Cut off after the labels: only the record is missing.
	done := x.comment()
	x = partScene(t, "acme/app")
	x.merge(x.urls[0])
	x.issue().Labels = []string{"bug"}
	x.hub.Comments["acme/app/7"] = []map[string]any{{"id": 1, "body": done, "user": map[string]any{"login": "factory"}, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}}
	x.must()
	x.must()
	x.want("merged ticket.parted", "open", 1)
}
