package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/scheduler/ledger"
	"github.com/sortie-ai/sortie/internal/domain"
)

type tickets struct {
	ports.Intake
	title string
}

func (i *tickets) Ticket(context.Context, domain.Issue) (contract.Ticket, *contract.Plan, error) {
	return contract.Ticket{Key: "T-1", Title: i.title, Author: "ann", URL: "file:1"}, nil, nil
}

// moody writes another plan every time, like a model.
type moody struct{ calls int }

func (m *moody) Plan(context.Context, ports.PlanIn) (contract.Plan, contract.Usage, error) {
	m.calls++
	return contract.Plan{Scope: fmt.Sprint("version ", m.calls), RiskClass: "code", ExpectedResult: "r",
		Changes:          []contract.Change{{Repo: "a/app", Files: []string{"x"}}},
		AcceptanceChecks: []contract.Check{{Name: "1", Command: "test -s x"}}}, contract.Usage{InputTokens: 5, Measured: true}, nil
}

type person struct {
	ports.Gates
	yes  bool
	seen []string
}

func (p *person) Authorize(ports.AuthRequest) ports.Decision { return ports.Decision{Allow: true} }
func (p *person) Approved(_ context.Context, _ contract.Ticket, plan contract.Plan) (ports.Decision, error) {
	p.seen = append(p.seen, plan.Scope)
	return ports.Decision{Allow: p.yes, Wait: !p.yes, Reason: "a person decides"}, nil
}

type noForge struct{ ports.Forge }

func (noForge) Remote(repo string) (string, []string, []string) { return repo, nil, nil }

func (noForge) Base(context.Context, string) (string, error) {
	return "", errors.New("reached the forge")
}

// An approval counts for exactly one plan, so a waiting ticket must keep its plan.
func TestAWaitingTicketKeepsItsPlan(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "route")
	file := filepath.Join(filepath.Dir(dir), "audit.jsonl")
	log, err := audit.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	book, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	in, planner, gate := &tickets{title: "one"}, &moody{}, &person{}
	r := &Router{cfg: &config.Config{}, log: log, actor: "test", Intake: in, planner: planner, gates: gate, forge: noForge{}, ledger: book}
	r.route.To.Repos = []string{"a/app"}
	do := func(want string) {
		t.Helper()
		r.Do(context.Background(), domain.Issue{Identifier: "T-1"})
		all := r.Results()
		if last := all[len(all)-1]; last.State+" "+last.Reason != want {
			t.Errorf("got %q %q, want %q", last.State, last.Reason, want)
		}
	}
	do("waiting a person decides")
	first, _ := os.ReadFile(file)
	do("waiting a person decides")
	do("waiting a person decides")
	if again, _ := os.ReadFile(file); len(again) != len(first) {
		t.Errorf("a ticket that still waits wrote to the audit log: %s", again[len(first):])
	}
	gate.yes = true
	do("failed reached the forge")
	do("failed reached the forge") // a failure must not ask the person again
	if planner.calls != 1 || strings.Join(gate.seen, ",") != "version 1,version 1,version 1,version 1,version 1" {
		t.Errorf("%d plans, the person saw %v", planner.calls, gate.seen)
	}
	in.title, gate.yes = "two", false // control: another ticket text needs another plan
	do("waiting a person decides")
	if planner.calls != 2 || gate.seen[len(gate.seen)-1] != "version 2" {
		t.Errorf("%d plans, the person saw %v", planner.calls, gate.seen)
	}
}
