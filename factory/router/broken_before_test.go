package router

import (
	"context"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/internal/domain"
)

// brokenTests is a check that fails without the change too.
type brokenTests struct {
	*drains
	says contract.Evidence
}

func (b brokenTests) Check(context.Context, ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	b.step("test")
	return []contract.Evidence{b.says, {Name: "node: node test", Result: "skipped", Summary: "no test found"}}, contract.Usage{}, nil
}

type beforeRecord struct {
	Before []results.FailedBefore `json:"failed_before"`
}

func TestRoundRecordsBrokenBefore(t *testing.T) {
	broken := contract.Evidence{Name: "go: go test", Result: "skipped", Summary: "exit code 1", BrokenBefore: true, FailedTests: "TestA\nTestB"}
	with := func(change func(e *contract.Evidence)) contract.Evidence {
		e := broken
		change(&e)
		return e
	}
	for name, c := range map[string]struct {
		says  contract.Evidence
		tests string
	}{
		"plain":                  {broken, "TestA\nTestB"},
		"a secret in a name":     {with(func(e *contract.Evidence) { e.FailedTests = "TestA\nhush-hush" }), ""},
		"a secret in the output": {with(func(e *contract.Evidence) { e.Log = "hush-hush" }), ""},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := judged(t, c.says)
			got := details[beforeRecord](t, p, "round")
			if len(got) != 1 || len(got[0].Before) != 1 || got[0].Before[0] != (results.FailedBefore{Check: "go: go test", Tests: c.tests}) {
				t.Errorf("%+v", got)
			}
			records, err := p.log.Records()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range records {
				if strings.Contains(string(r.Detail), "hush-hush") {
					t.Error("the audit log holds the secret:", r.Action)
				}
			}
		})
	}
	t.Run("another skip", func(t *testing.T) {
		p, _ := judged(t, contract.Evidence{Name: "go: go test", Result: "skipped", Summary: "no test found"})
		if got := details[beforeRecord](t, p, "round"); len(got) != 1 || len(got[0].Before) != 0 {
			t.Errorf("%+v", got)
		}
	})
	t.Run("after a drain", func(t *testing.T) {
		d := newDrains(t, &plant{})
		once := func(at string) (Result, string) {
			d.at, d.steps = at, nil
			d.order.Store(false)
			r := d.router(t)
			r.checks[0] = brokenTests{d, broken}
			r.Do(t.Context(), domain.Issue{Identifier: "1"})
			return r.Results()[0], strings.Join(d.steps, ", ")
		}
		r, _ := once("test 1")
		d.waits(t, r, 0)
		if got := details[beforeRecord](t, d.plant, "round"); len(got) != 0 {
			t.Fatalf("a round before the drain: %+v", got)
		}
		if r, steps := once(""); r.State != "opened" || steps != "review 1" {
			t.Fatalf("%s: %s, it did %s", r.State, r.Reason, steps)
		}
		got := details[beforeRecord](t, d.plant, "round")
		if len(got) != 1 || len(got[0].Before) != 1 || got[0].Before[0] != (results.FailedBefore{Check: "go: go test", Tests: "TestA\nTestB"}) {
			t.Errorf("%+v", got)
		}
	})
}
