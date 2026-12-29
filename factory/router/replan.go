package router

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// replan is the state of a change that needs another plan. It never leaves run.
const replan = "replan"

// maxPlans is how many plans of one run may be thrown away. Each new one also takes a try of the job.
const maxPlans = 2

const secretAdvice = `

Take the secret out, also from tests, examples and comments. The program reads a real value from its
environment or its secret store. A test uses a short word that is visibly no secret, such as "fake".
Do not hide, split or encode the value: every change is scanned.`

// blocker names what refused a change, without the details that differ from try to try.
func blocker(why string) string {
	if strings.HasSuffix(why, " is outside the plan") {
		return "outside the plan"
	}
	why, _, _ = strings.Cut(why, " failed with ")
	why, _, _ = strings.Cut(why, " belongs to class ")
	return why
}

// discard throws the plan and its work away, and keeps for the planner why it did not work. The
// next plan goes through the same rules and approvals as the first one.
func (j *job) discard(why string) error {
	j.plans++
	plan, err := json.MarshalIndent(j.plan, "", "  ")
	if err != nil {
		return err
	}
	if len(why) > 20_000 {
		why = strings.ToValidUTF8(why[:20_000], "") + "\n[cut]"
	}
	j.refused += fmt.Sprintf("# Plan %d\n\n```json\n%s\n```\n\n# Why its change was refused twice\n\n%s\n\n", j.plans, plan, why)
	if err := j.record("replan", j.ticket.Key, map[string]any{"plan": j.plans, "limit": maxPlans, "cause": j.withheld(strings.SplitN(why, "\n", 2)[0])}); err != nil {
		return err
	}
	if err := os.RemoveAll(j.tmp); err != nil {
		return err
	}
	j.tmp, j.units, j.kept, j.asked = "", nil, nil, ""
	return nil
}
