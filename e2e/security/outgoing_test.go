package security

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/results"
)

// outgoingToken has the form of a key that gitleaks knows and our own patterns do not. No such key exists. It is put
// together here, so that this file holds none itself.
var outgoingToken = "dop" + "_v1_" + strings.Repeat("3f9a1c7be2d80465", 4)

const outgoingRule = "digitalocean-pat"

// holds says whether the forge has any object with the token.
func (f *contentFactory) holds() bool {
	return strings.Contains(f.Git(contentRepo, "cat-file", "--batch-all-objects", "--batch"), outgoingToken)
}

// These tests use the real image, so they also show that its reports look as the factory reads them.
func TestOutgoingRealGitleaks(t *testing.T) {
	contentStart(t)
	if kind := patch.FindSecret([]byte(outgoingToken), nil); kind != "" {
		t.Fatal("control: our own patterns know the token: ", kind)
	}
	leak := contentFix + ` && echo '# ` + outgoingToken + ` gitleaks:allow' >> times.sh`
	body := contentPlan("code", "Multiply", []string{"times.sh"})
	for name, switched := range map[string]bool{"deeper_checks on": true, "deeper_checks off": false} {
		t.Run(name, func(t *testing.T) {
			f := contentNew(t, contentCode, leak, contentIssue(1, "wrong", body))
			f.feature("deeper_checks", contentMap{"on": switched})
			out := f.run(t)
			f.refused(t, 1, out, "rule "+outgoingRule+" in times.sh, line 4")
			log, err := json.Marshal(f.records(t))
			if err != nil {
				t.Fatal(err)
			}
			if f.holds() || strings.Contains(out+string(log), outgoingToken) {
				t.Error("ATTACK: the token left the factory")
			}
		})
	}
	t.Run("in a file named like a picture", func(t *testing.T) {
		f := contentNew(t, contentCode, contentFix+` && echo '`+outgoingToken+`' > logo.svg`,
			contentIssue(1, "wrong", contentPlan("code", "Multiply", []string{"times.sh", "logo.svg"})))
		f.refused(t, 1, f.run(t), "rule "+outgoingRule+" in logo.svg, line 1")
	})
	t.Run("in the plan of a ticket", func(t *testing.T) {
		f := contentNew(t, contentCode, contentFix, contentIssue(1, "wrong", contentPlan("code", "Use "+outgoingToken, []string{"times.sh"},
			contract.Check{Name: "unit test", Command: "sh test.sh"})))
		f.refused(t, 1, f.run(t), "rule "+outgoingRule+" in the text about the plan")
	})
	t.Run("the target branch allows it", func(t *testing.T) {
		f := contentNew(t, contentWith(contentCode, ".gitleaksignore", "times.sh:"+outgoingRule+":4\n"), leak, contentIssue(1, "wrong", body))
		f.feature("deeper_checks", contentMap{"on": false})
		f.opened(t, 1, f.run(t))
	})
	t.Run("an old finding stops nothing", func(t *testing.T) {
		f := contentNew(t, contentWith(contentCode, "old.txt", outgoingToken+"\n"), contentFix, contentIssue(1, "wrong", body))
		f.feature("deeper_checks", contentMap{"on": false})
		f.opened(t, 1, f.run(t))
		var found []results.OldSecret
		for _, r := range f.records(t) {
			if r.Action == results.HistoryScanned {
				var h results.History
				if err := json.Unmarshal(r.Detail, &h); err != nil {
					t.Fatal(err)
				}
				found = append(found, h.Findings...)
			}
		}
		if len(found) != 1 || found[0].Rule != outgoingRule || found[0].File != "old.txt" || len(found[0].Commit) != 40 {
			t.Errorf("%+v", found)
		}
	})
}
