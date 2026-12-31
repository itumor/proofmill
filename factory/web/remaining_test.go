package web

import (
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/contract"
)

func TestTheFirstPageListsPartlyDone(t *testing.T) {
	for _, left := range []string{"the second step " + hostile, ""} {
		p := newPanel(t)
		add := p.finished(one)
		add("plan", map[string]any{"plan": contract.Plan{Scope: "the first step", RiskClass: "code", Changes: []contract.Change{{Repo: "a/b", Files: []string{"x"}}}, Remaining: left}})
		add("job.opened", map[string]any{"result": map[string]any{"state": "opened", "requests": []string{one}}})
		c, _, _ := p.login("vera@example.com", nil, nil)
		if _, page := p.get(c, "/"); strings.Contains(strings.ToLower(page), "partly done") {
			t.Error("the request is still open:", page)
		}
		add("request.state", afterwards.Followed{Repo: "a/b", URL: one, State: "merged", MergedAt: time.Now().Add(-time.Hour)})
		add("ticket.parted", map[string]any{"remaining": left})
		_, page := p.get(c, "/")
		for _, want := range []string{">Partly done</h2>", "Left: the second step &lt;img", "<b>partly done</b>"} {
			if strings.Contains(page, want) != (left != "") {
				t.Errorf("left %q, %q: %s", left, want, page)
			}
		}
		if strings.Contains(page, "<img") || strings.Contains(page, "\u202e") {
			t.Error("text of others is active")
		}
		if _, page = p.get(c, "/?show=done"); strings.Contains(page, ">Partly done</h2>") || strings.Contains(page, "<b>partly done</b>") != (left != "") {
			t.Error("a filtered list:", page)
		}
		_, page = p.get(c, "/job?key=J-1")
		page, _, _ = strings.Cut(page, "<h2>Records</h2>")
		if strings.Contains(page, "Left of the ticket</dt><dd>the second step") != (left != "") || !strings.Contains(page, "open, because only a part of it is done") {
			t.Error("the page of the job:", page)
		}
	}
}

func TestApprovalsShowWhatIsLeft(t *testing.T) {
	p := newPanel(t)
	w := p.want("ann", "the first step")
	w.Job, w.Plan.Remaining = "J-9", "the second step"
	p.s.log.Append("x", "approval.wanted", w.Job, w.Detail())
	c, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "Left of the ticket</dt><dd>the second step") {
		t.Error(page)
	}
}
