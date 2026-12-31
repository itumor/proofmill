package router

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

func TestASecretInRemainingIsRefused(t *testing.T) {
	bad := planned(func(p *contract.Plan) { p.Remaining = fakePair })
	l := &leaky{plant: &plant{gates: rules{}}, plans: []contract.Plan{bad}}
	r := l.do(t, nil)
	if r.State != "refused" || len(l.plant.fed) != 0 || len(l.asked) != 2 || !strings.Contains(l.asked[1], "password or token in the field remaining") {
		t.Errorf("%s: %s, the planner read %q", r.State, r.Reason, l.asked)
	}
	for where, text := range map[string]string{"the reason": r.Reason, "the text for the planner": strings.Join(l.asked, ""), "the log": l.plant.everything(t)} {
		if strings.Contains(text, fakeValue) {
			t.Error("the value is in", where)
		}
	}
}

func TestTheRequestSaysWhatIsLeft(t *testing.T) {
	u := &unit{repo: "a/app", scope: []string{"x"}}
	if got := body(contract.Ticket{Key: "T-1"}, planned(func(p *contract.Plan) { p.Remaining = "the\nsecond step" }), u, 1, "h"); !strings.Contains(got, "\nLeft:     the second step\n") {
		t.Error(got)
	}
	if got := body(contract.Ticket{Key: "T-1"}, planned(nil), u, 1, "h"); strings.Contains(got, "Left:") {
		t.Error(got)
	}
}
