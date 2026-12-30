package provider

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
)

// An external check that ends without evidence, or not well, has not passed.
func TestVerdicts(t *testing.T) {
	passed := contract.Evidence{Name: "plan: unit", Result: "passed"}
	for name, c := range map[string]struct {
		state, problem string
		ev             []contract.Evidence
		says           string // the summary of the failed entry that is added; empty: none is
	}{
		"evidence":                    {"succeeded", "", []contract.Evidence{passed}, ""},
		"no evidence":                 {"succeeded", "", nil, "succeeded: the external check gave no evidence"},
		"no evidence and a reason":    {"succeeded", "no runner", nil, "succeeded: no runner"},
		"broken without evidence":     {"failed", "", nil, "failed: the external check gave no evidence"},
		"broken after a passed entry": {"failed", "it crashed", []contract.Evidence{passed}, "failed: it crashed"},
	} {
		t.Run(name, func(t *testing.T) {
			got := verdicts("external tests", c.state, c.problem, c.ev)
			if len(got) < len(c.ev) || len(c.ev) > 0 && got[0] != c.ev[0] {
				t.Fatalf("the evidence of the program is lost: %+v", got)
			}
			added := got[len(c.ev):]
			if c.says == "" {
				if len(added) != 0 {
					t.Errorf("added %+v", added)
				}
				return
			}
			if len(added) != 1 || added[0].Name != "external tests" || added[0].Result != "failed" || !strings.Contains(added[0].Summary, c.says) {
				t.Errorf("added %+v, want one failed entry that says %q", added, c.says)
			}
		})
	}
}
