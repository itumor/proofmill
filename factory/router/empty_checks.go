package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/factory/scratch"
)

// swap is the detail of a record with the action swapAction: what became of the checks that prove nothing.
type swap struct {
	Plan     string   `json:"plan_sha256,omitempty"` // of the new plan; empty: the first one stays
	Empty    []string `json:"empty"`                 // the names of the checks that the planner was asked about
	Replaced []string `json:"replaced,omitempty"`
	LeftOut  []string `json:"left_out,omitempty"`
	Kept     string   `json:"kept,omitempty"` // why the first plan stays
}

const swapAction = "plan.checks"

// replaceEmpty tries the acceptance checks of j.plan before there is a change, and asks the planner once to replace
// those that prove nothing. Whatever goes wrong with that, the first plan stays: only a limit, a drain or the end of
// the run stops the job here, and then the state is not empty.
func (j *job) replaceEmpty(ctx context.Context, in ports.PlanIn) (string, error) {
	planner, ok := j.planner.(ports.Replacer)
	if !j.route.ReplaceEmptyChecks || !ok {
		return "", nil
	}
	var prober ports.Prober
	for _, c := range j.tests {
		if p, ok := c.(ports.Prober); ok && prober == nil {
			prober = p
		}
	}
	together, err := j.together()
	if prober == nil || err != nil { // the job ends with this error soon
		return "", nil
	}
	stops := func(err error) bool {
		return ctx.Err() != nil || errors.Is(err, audit.ErrLimit) || errors.As(err, new(drain))
	}
	keep := func(s swap, why error) (string, error) {
		if stops(why) {
			return "failed", why
		}
		s.Kept = j.withheld(why.Error())
		if err := j.record(swapAction, j.ticket.Key, s); err != nil {
			return "failed", err
		}
		return "", nil
	}
	found := swap{Empty: []string{}}

	dir, remove, err := scratch.Dir("proofmill-probe-")
	if err != nil {
		return "failed", err
	}
	defer remove()
	first := j.plan
	units, err := j.bases(ctx, dir)
	if err != nil {
		return keep(found, fmt.Errorf("the checks could not be tried before the writer: %w", err))
	}
	try := func(p contract.Plan) (trial, error) { return j.trial(ctx, prober, units, p, len(together) > 0) }
	was, err := try(first)
	if err != nil {
		return keep(found, fmt.Errorf("the checks could not be tried before the writer: %w", err))
	}
	var empty []ports.EmptyCheck
	for i, k := range first.AcceptanceChecks {
		if was.replaceable(first, i) {
			found.Empty = append(found.Empty, k.Name)
			empty = append(empty, ports.EmptyCheck{Name: k.Name, Command: k.Command, Repo: k.Repo, Reason: was.empty[i]})
		}
	}
	if len(empty) == 0 {
		return "", nil
	}

	if err := j.ask(); err != nil {
		return "failed", err
	}
	second, used, bad := planner.Replace(ctx, in, first, empty)
	if err := j.spent(ctx, used, bad); bad != nil {
		return keep(found, err)
	} else if err != nil { // the answer reached the limit, and is paid for
		return "failed", err
	}
	// The rules about secrets come first, before anything below repeats a part of the answer. They look at all of it,
	// also with gitleaks: false only means that a secret does not lead to a further question.
	for _, rule := range []func() error{
		func() error { _, err := j.clean(ctx, second, false); return err },
		func() error { _, err := j.sifted(ctx, second, false); return err },
		func() error { return j.fits(second) },
		func() (err error) { found.Replaced, found.LeftOut, err = exchanged(first, second, was); return err },
		func() error {
			now, err := try(second)
			if err != nil {
				return fmt.Errorf("the new checks could not be tried: %w", err)
			}
			return now.holds(second)
		},
	} {
		if err := rule(); err != nil {
			return keep(swap{Empty: found.Empty}, fmt.Errorf("the first plan stays: %w", err))
		}
	}
	found.Plan = ledger.Print(second)
	if err := j.record(swapAction, j.ticket.Key, found); err != nil {
		return "failed", err
	}
	j.plan, j.swapped = second, &found
	return "", nil
}

// bases clones the newest base of each repo of the plan, in the order in which the judge gets them.
func (j *job) bases(ctx context.Context, dir string) (units []*unit, err error) {
	for _, repo := range j.mergeOrder() {
		i := slices.IndexFunc(j.plan.Changes, func(c contract.Change) bool { return c.Repo == repo })
		if i < 0 {
			continue
		}
		u := &unit{repo: repo, clone: filepath.Join(dir, fmt.Sprintf("clone-%d", i))}
		if u.base, err = j.forge.Base(ctx, repo); err != nil {
			return nil, err
		}
		u.url, u.env, u.secrets = j.forge.Remote(repo)
		if _, err := patch.Git(ctx, dir, u.env, nil, "clone", "--quiet", "--depth", "1", "--no-tags", "--branch", u.base, "--", u.url, u.clone); err != nil {
			return nil, err
		}
		units = append(units, u)
	}
	return units, nil
}

// trial is what the checks of a plan say before there is a change.
type trial struct {
	empty []string // for each check why it proves nothing in a repo where it runs; empty: it can fail in all of them
	some  []bool   // for each check whether it can fail in a repo
	bare  string   // a repo in which no check can fail
}

// trial runs the checks of p, whose repos are those of units.
func (j *job) trial(ctx context.Context, prober ports.Prober, units []*unit, p contract.Plan, together bool) (trial, error) {
	w, err := j.worker()
	if err != nil {
		return trial{}, err
	}
	var in []ports.CheckIn
	for _, u := range units {
		one := j.checkIn(u, w)
		one.Plan = p
		one.Plan.AcceptanceChecks = p.ChecksOf(u.repo)
		in = append(in, one)
	}
	all, err := prober.Probe(ctx, in, together)
	if err != nil {
		return trial{}, err
	}
	if len(all) != len(in) {
		return trial{}, fmt.Errorf("the checks were tried in %d of %d repos", len(all), len(in))
	}
	out := trial{empty: make([]string, len(p.AcceptanceChecks)), some: make([]bool, len(p.AcceptanceChecks))}
	for n, u := range units {
		if len(all[n]) != len(in[n].Plan.AcceptanceChecks) {
			return trial{}, fmt.Errorf("%d of %d checks of %s were tried", len(all[n]), len(in[n].Plan.AcceptanceChecks), u.repo)
		}
		bare, next := true, 0
		for i, k := range p.AcceptanceChecks {
			if k.Repo != "" && k.Repo != u.repo {
				continue
			}
			if why := all[n][next].Empty; why == "" {
				bare, out.some[i] = false, true
			} else if out.empty[i] == "" {
				out.empty[i] = why
				if len(units) > 1 {
					out.empty[i] += " (in " + u.repo + ")"
				}
			}
			next++
		}
		if bare && out.bare == "" {
			out.bare = u.repo
		}
	}
	for i, why := range out.empty {
		if why != "" && out.some[i] {
			out.empty[i] = why + "; it can fail in another repo, so replace it and do not leave it out"
		}
	}
	return out, nil
}

// replaceable says whether check i of p proves nothing in a repo and may change. A regression check never does.
func (t trial) replaceable(p contract.Plan, i int) bool {
	return t.empty[i] != "" && !p.AcceptanceChecks[i].Regression
}

// holds says why p, whose checks t tried, may not take the place of the first plan.
func (t trial) holds(p contract.Plan) error {
	for i, k := range p.AcceptanceChecks {
		if t.replaceable(p, i) {
			return fmt.Errorf("the check %q of the second answer proves nothing either", k.Name)
		}
	}
	if t.bare != "" {
		return fmt.Errorf("the second answer leaves no check for %s that can fail", t.bare)
	}
	return nil
}

// exchanged compares the second answer with the first plan, and names the checks that it replaced and left out. Only
// those that prove nothing may differ, and only in their command, because the ticket can ask for the name. One that can
// fail in another repo may not go, or that repo loses a proof.
func exchanged(first, second contract.Plan, was trial) (replaced, left []string, err error) {
	next := 0
	for i, k := range first.AcceptanceChecks {
		var now contract.Check
		if next < len(second.AcceptanceChecks) {
			now = second.AcceptanceChecks[next]
		}
		if was.replaceable(first, i) {
			mine := k
			mine.Command = now.Command
			if now != mine {
				if was.some[i] {
					return nil, nil, fmt.Errorf("the second answer leaves out the check %q, which can fail in another repo", k.Name)
				}
				left = append(left, k.Name)
				continue
			}
			if now != k { // else it still proves nothing, which the trial finds
				replaced = append(replaced, k.Name)
			}
		} else if now != k {
			return nil, nil, fmt.Errorf("the second answer changes the check %q, which was not asked for", k.Name)
		}
		next++
	}
	if next < len(second.AcceptanceChecks) {
		return nil, nil, errors.New("the second answer has a check that is in no place of the first plan")
	}
	first.AcceptanceChecks, second.AcceptanceChecks = nil, nil
	if ledger.Print(first) != ledger.Print(second) {
		return nil, nil, errors.New("the second answer changes another part of the plan than its checks")
	}
	return replaced, left, nil
}

// recallSwap finds in the log what an earlier run replaced in the plan that this one goes on with.
func (j *job) recallSwap() error {
	if j.kept == nil {
		return nil
	}
	recs, err := j.log.Records()
	if err != nil {
		return err
	}
	sum := ledger.Print(j.plan)
	for _, r := range slices.Backward(recs) {
		if r.Job != j.ticket.Key || r.Action != swapAction {
			continue
		}
		var s swap
		if json.Unmarshal(r.Detail, &s) == nil && s.Plan == sum {
			j.swapped = &s
			return nil
		}
	}
	return nil
}

// note names the checks that were replaced or left out, for the request. It is empty for another plan than the new one.
func (s *swap) note(p contract.Plan) string {
	if s == nil || s.Plan != ledger.Print(p) {
		return ""
	}
	list := ""
	for _, n := range s.Replaced {
		list += "Replaced: " + oneLine(n) + "\n"
	}
	for _, n := range s.LeftOut {
		list += "Left out: " + oneLine(n) + "\n"
	}
	return "\nThese checks of the first plan could not fail, so the planner replaced them or left them out before the writer started:\n\n" + Fence(list)
}
