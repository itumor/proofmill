package router

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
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
	return j.restart(fmt.Sprintf("# Plan %d\n\n```json\n%s\n```\n\n# Why its change was refused twice\n\n%s\n\n", j.plans, plan, why), why)
}

// restart gives the planner told about the plan that did not work, and clears the way for the next one.
func (j *job) restart(told, why string) error {
	j.refused, j.gone = j.refused+told, ledger.Print(j.plan)
	if err := j.record("replan", j.ticket.Key, map[string]any{"plan": j.plans, "limit": maxPlans, "cause": j.withheld(strings.SplitN(why, "\n", 2)[0])}); err != nil {
		return err
	}
	if j.remove != nil {
		if err := j.remove(); err != nil {
			return err
		}
	}
	j.tmp, j.remove, j.units, j.kept, j.asked = "", nil, nil, nil, ""
	return nil
}

// planSecret says where a plan holds something that looks like a secret. It never holds the value.
type planSecret struct{ where string }

func (e planSecret) Error() string { return "the plan contains a " + e.where }

// withhold is discard for a plan with a secret. The planner gets the place and not the plan, which
// would repeat the value.
func (j *job) withhold(leak planSecret) error {
	j.plans++
	j.leaked = true
	return j.restart(fmt.Sprintf("# Plan %d\n\nThis plan is not shown, and no change was made for it.\n\n# Why it was refused\n\n%s.%s\n\n", j.plans, leak, planAdvice), leak.Error())
}

const planAdvice = `

Every plan is scanned, and a text that looks like a password or a token is refused, also when it is a false
alarm. Make the plan again without it. A check does not hold a config file or the value of a password or
token: a test writes such a file itself. Do not hide, split or encode the value, and do not repeat it.`

// clean looks for a secret in p, in the text that publish would put into the requests. An empty state
// means that there is none. With other, the planner may make one new plan: nobody wrote or approved p.
func (j *job) clean(ctx context.Context, p contract.Plan, other bool) (string, error) {
	var known []string
	if j.forge != nil {
		for _, repo := range j.route.To.Repos {
			_, _, secrets := j.forge.Remote(repo)
			known = append(known, secrets...)
		}
	}
	find := func(p contract.Plan) string {
		units := []*unit{{}} // for a plan without a change, which is refused later
		for _, c := range p.Changes {
			units = append(units, &unit{repo: c.Repo, scope: c.Files})
		}
		for _, u := range units {
			if kind := patch.FindSecret([]byte(j.title()+"\n"+j.text(p, u, 0, "")), known); kind != "" {
				return kind
			}
		}
		return ""
	}
	kind := find(p)
	if kind == "" {
		return "", nil
	}
	refused := fmt.Errorf("refused: the ticket or plan contains a %s", kind)
	if !other || j.leaked || j.plans >= maxPlans || find(contract.Plan{}) != "" { // no plan takes it out of the ticket
		return "refused", refused
	}
	leak := planSecret{leaks(p, kind, known)}
	if ok, err := j.again(ctx, "plan", "", leak.Error()); err != nil {
		return "failed", err
	} else if !ok {
		return "refused", refused
	}
	return replan, leak
}

// leaks names the kind and the place of each secret in p. A check and a change have a number and not
// their name, which can hold the value. kind is the one of the whole plan, for a secret that no single
// field holds.
func leaks(p contract.Plan, kind string, known []string) string {
	var out []string
	look := func(place, text string) bool {
		found := patch.FindSecret([]byte(oneLine(Visible(text))), known)
		if found != "" {
			out = append(out, found+" in "+place)
		}
		return found != ""
	}
	look("the field scope", p.Scope)
	look("the field expected_result", p.ExpectedResult)
	look("the field remaining", p.Remaining)
	look("the field risk_class", p.RiskClass)
	for i, c := range p.Changes {
		look(fmt.Sprintf("the files of change %d", i+1), strings.Join(c.Files, ", "))
	}
	for i, c := range p.AcceptanceChecks {
		name := look(fmt.Sprintf("the name of acceptance check %d", i+1), c.Name)
		command := look(fmt.Sprintf("the command of acceptance check %d", i+1), c.Command)
		if !name && !command {
			look(fmt.Sprintf("acceptance check %d, its name and command together", i+1), c.Name+" = "+c.Command)
		}
	}
	if len(out) == 0 {
		return kind + " in the plan as a whole"
	}
	return strings.Join(out, ", and a ")
}
