package gates

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
)

// desk is the gate as a run sees it, with a policy file that can change between two runs.
type desk struct {
	t       *testing.T
	dir     string
	log     *audit.Log
	version int
}

func newDesk(t *testing.T) *desk {
	d := &desk{t: t, dir: t.TempDir()}
	var err error
	if d.log, err = audit.Open(audit.File(d.dir)); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *desk) people(people string) {
	d.version++
	text := fmt.Sprintf("version: %d\nplan_approval: [all]\npeople:\n  - { id: rita@x, role: operator }\n%s", d.version, people)
	if err := os.WriteFile(filepath.Join(d.dir, "p.yaml"), []byte(text), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

func (d *desk) run(t contract.Ticket, p contract.Plan) ports.Decision {
	d.t.Helper()
	c := &config.Config{Dir: d.dir, Features: map[string]config.Feature{"gates": {On: true, Settings: map[string]any{"policy": "p.yaml"}}, "audit": {On: true}}}
	g, err := newGates(ports.Env{Config: c, Data: filepath.Join(d.dir, "route"), Record: func(action, job string, detail any) error {
		_, err := d.log.Append("run", action, job, detail)
		return err
	}})
	if err != nil {
		d.t.Fatal(err)
	}
	got, err := g.Approved(d.t.Context(), t, p)
	if err != nil {
		d.t.Fatal(err)
	}
	return got
}

// open returns the plans that the panel shows to an approver.
func (d *desk) open() (scopes []string) {
	d.t.Helper()
	recs, err := d.log.Records()
	if err != nil {
		d.t.Fatal(err)
	}
	for _, w := range policy.Open(recs) {
		scopes = append(scopes, w.Plan.Scope)
	}
	return scopes
}

func (d *desk) answer(who string, t contract.Ticket, p contract.Plan, yes bool) {
	d.log.Append(who, "approval.answer", t.Key, policy.Answered{Hash: policy.Want(t, p).Hash(), Approve: yes, By: who})
}

func job(body, scope, repo string) (contract.Ticket, contract.Plan) {
	return contract.Ticket{Key: "acme-app-1", Title: "t", Body: body, Author: "rita@x", URL: "u"},
		contract.Plan{Scope: scope, RiskClass: "code", Changes: []contract.Change{{Repo: repo, Files: []string{"a"}}}}
}

func TestANewPlanReplacesTheOldQuestion(t *testing.T) {
	d := newDesk(t)
	d.people("  - { id: anna@x, role: approver }\n")
	expect := func(when string, want ...string) {
		t.Helper()
		if got := d.open(); strings.Join(got, ", ") != strings.Join(want, ", ") {
			t.Errorf("%s: the page asks about %q, want %q", when, got, want)
		}
	}
	t1, p1 := job("text", "first", "acme/app")
	d.run(t1, p1)
	expect("control: one question", "first")
	_, p2 := job("text", "second", "acme/app") // the config changed, so the factory planned again
	d.run(t1, p2)
	expect("after a new plan", "second")
	t3, p3 := job("new text", "third", "acme/other") // the ticket was edited
	d.run(t3, p3)
	expect("after an edit", "third")
	d.run(t1, p1) // the edit was taken back, and a plan inside the ticket is the same as before
	expect("after the edit was taken back", "first")
	d.run(t1, p1)
	expect("after another run", "first")
	d.answer("anna@x", t1, p1, true)
	expect("after the answer")
	if got := d.run(t1, p1); !got.Allow {
		t.Errorf("control: an approved plan does not pass: %+v", got)
	}

	// Two routes may share a ticket, each for a repo of its own. Both questions are real.
	a, pa := job("shared", "for the app", "acme/app")
	_, pb := job("shared", "for the site", "acme/site")
	d.run(a, pa)
	d.run(a, pb)
	expect("one ticket on two routes", "for the app", "for the site")
}

func TestAnApprovalThatNoLongerCountsAsksAgain(t *testing.T) {
	d := newDesk(t)
	bob := "  - { id: bob@x, role: approver }\n"
	d.people("  - { id: anna@x, role: approver }\n" + bob)
	tk, p := job("text", "plan", "acme/app")
	d.run(tk, p)
	d.answer("anna@x", tk, p, true)
	d.people(bob) // anna has left before the next run
	got := d.run(tk, p)
	if got.Allow {
		t.Fatal("the approval of somebody without a role counts")
	}
	if !got.Wait || !strings.Contains(got.Reason, "anna@x") {
		t.Errorf("another person cannot decide, and the reason does not say whose answer is void: %+v", got)
	}
	if q := d.open(); len(q) != 1 {
		t.Fatalf("questions: %q", q)
	}
	if again := d.run(tk, p); again.Allow || !again.Wait || len(d.open()) != 1 {
		t.Errorf("a second run: %+v %q", again, d.open())
	}
	d.answer("bob@x", tk, p, true)
	if got = d.run(tk, p); !got.Allow {
		t.Errorf("the approval of another person does not count: %+v", got)
	}

	// Control: a rejection stays final, whoever gave it.
	tk, p = job("other", "bad plan", "acme/app")
	d.run(tk, p)
	d.answer("bob@x", tk, p, false)
	d.people("  - { id: cy@x, role: approver }\n")
	if got = d.run(tk, p); got.Allow || got.Wait {
		t.Errorf("a rejected plan came back: %+v", got)
	}
}
