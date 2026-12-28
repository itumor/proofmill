//go:build judgecore

package judge

// These proofs need docs/factory/judge/core-changes.patch. core.sh runs them on a copy that has it.
// Remove the build tag once the patch is in the core.

import (
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
)

var withCI = with(shop, ".gitea/workflows/ci.yml", "on: push\n")

// The local check cannot see the bug, only the CI can.
func ciJob(worker string, ci func(int) ports.RequestState) job {
	return job{base: withCI, worker: worker, plan: plan("code", "test -s times.sh", "times.sh"), rounds: 2, ci: ci}
}

func TestCoreCI(t *testing.T) {
	const first = `if grep -q 'want 12 got 7' ../job/feedback.txt; then ` + repair + `; else echo '# first try' >> times.sh; fi`
	t.Run("a CI log goes back to the worker", func(t *testing.T) {
		t.Parallel()
		r := run(t, ciJob(first, func(n int) ports.RequestState {
			if n == 1 {
				return ports.RequestState{CI: "failed", CILog: "want 12 got 7"}
			}
			return ports.RequestState{CI: "passed"}
		}))
		r.passed(t)
		if got := gitIn(t, r.repo, "rev-list", "--count", "main..proofmill/T-1"); got != "2" {
			t.Error("want the repair as a second commit on the same branch, got", got)
		}
		if got := gitIn(t, r.repo, "show", "proofmill/T-1:times.sh"); !strings.Contains(got, "$1 * $2") {
			t.Error("the branch holds", got)
		}
	})
	t.Run("a CI that always fails stops at the limit", func(t *testing.T) {
		t.Parallel()
		r := run(t, ciJob("date +%N >> times.sh", func(int) ports.RequestState { return ports.RequestState{CI: "failed", CILog: "no"} }))
		if r.State != "failed" || !strings.Contains(r.Reason, "no repair round is left") || r.rounds != 3 {
			t.Errorf("%s: %s, %d rounds", r.State, r.Reason, r.rounds)
		}
	})
	t.Run("a secret in the CI log stays out", func(t *testing.T) {
		t.Parallel()
		key := "AK" + "IAFAKEFAKEFAKEFAKE"
		w := `if grep -q AKIA ../job/feedback.txt; then exit 9; elif grep -q 'log withheld' ../job/feedback.txt; then ` + repair + `; else echo '# first' >> times.sh; fi`
		run(t, ciJob(w, func(n int) ports.RequestState {
			if n == 1 {
				return ports.RequestState{CI: "failed", CILog: "key " + key}
			}
			return ports.RequestState{CI: "passed"}
		})).passed(t)
	})
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		j := ciJob(first, func(int) ports.RequestState { t.Error("the CI was asked"); return ports.RequestState{} })
		j.features = map[string]config.Feature{"tests": off()}
		run(t, j).passed(t)
	})
}

func TestCoreClass(t *testing.T) {
	j := job{base: shop, worker: write(map[string]string{"x.sql": "DROP TABLE a;\n"}), plan: plan("code", "test -s x.sql", "x.sql"),
		features: map[string]config.Feature{"deeper_checks": off()}}
	run(t, j).refused(t, "class data_deletion")
}

func TestCoreGuide(t *testing.T) {
	j := job{base: shop, worker: "grep -q 'gofmt' ../job/guide.md && grep -q 'fix-a-failing-go-test' ../job/guide.md && " + repair, packs: []string{"go"},
		plan: plan("code", "sh test.sh", "times.sh"), features: map[string]config.Feature{"deeper_checks": off()}}
	run(t, j).passed(t)
	j.packs = nil // control
	run(t, j).refused(t, "exit code 1")
}
