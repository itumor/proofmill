package web

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

// Only the classes in plan_approval wait. A page that promises more makes people feel safe.
func TestApprovalsPageNamesWhatWaits(t *testing.T) {
	p := newPanel(t)
	p.writePolicy("2", people+"plan_approval: []\n")
	c, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "no plan waits for a person") {
		t.Error("nothing waits, and the page does not say so:", page)
	}
	p.writePolicy("3", people+"plan_approval: [dependency, secrets]\n")
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "dependency, secrets") || strings.Contains(page, "network") {
		t.Error("the page does not name the classes of the policy:", page)
	}
	p.writePolicy("4", people+"plan_approval: [all]\n")
	if _, page := p.get(c, "/approvals"); !strings.Contains(page, "Every plan") {
		t.Error("every plan waits, and the page does not say so:", page)
	}
}

func TestCostNamesWhatItCounts(t *testing.T) {
	p := newPanel(t)
	p.s.log.Append("x", "gate.start", "J-1", ports.Decision{Allow: true})
	p.s.log.Append("x", "usage", "J-1", audit.Spend{Role: "rest", Usage: contract.Usage{USD: .5, Measured: true}})
	c, _, _ := p.login("vera@example.com", nil, nil)
	for _, path := range []string{"/cost", "/job?key=J-1"} {
		if _, page := p.get(c, path); strings.Contains(page, "rest,") || !strings.Contains(page, "model not named") {
			t.Errorf("%s: a use without a model reads like a broken name", path)
		}
	}
	recs, _ := p.s.log.Records()
	if _, page := p.get(c, "/cost"); !strings.Contains(page, "The tables count everything since "+recs[0].At[:10]) {
		t.Error("the page does not say for which time the tables are")
	}
}

// After an approval that does not count any more the job waits again, although no job record follows.
func TestAskedAgain(t *testing.T) {
	list := []audit.Record{{Action: "gate.start", Job: "J"}, {Action: "approval.wanted", Job: "J"},
		{Action: "approval.answer", Job: "J", Detail: json.RawMessage(`{"approve":true,"by":"anna"}`)}}
	if j := rows(list)[0]; j.State != "approved" {
		t.Fatal("control:", j.State)
	}
	if j := rows(append(list, audit.Record{Action: "approval.wanted", Job: "J"}))[0]; j.State != "waiting" || j.Reason == "" || j.Where() != "Approval" {
		t.Errorf("%s at %s: %q", j.State, j.Where(), j.Reason)
	}
}

// On a phone the chart must start at today, and every page must be in sight in the menu.
func TestPhoneStyles(t *testing.T) {
	css, _ := os.ReadFile("style.css")
	_, phone, _ := strings.Cut(string(css), "@media (max-width: 48rem)")
	if strings.Contains(phone, "nowrap; order: 3; overflow-x: auto") || !strings.Contains(string(css), ".scroll { direction: rtl;") {
		t.Error("the menu or the chart hides its end on a phone")
	}
}
