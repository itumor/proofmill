package router

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/order"
)

// inOrder ends the reason of a job that waits for its turn, and byPerson that of one whose wait only a person
// can end. The package results knows both.
const (
	inOrder  = "(orchestrate)"
	byPerson = ", so a person has to look " + inOrder
)

// turns makes the question and its answer in the log one step for all routes of this process. Only one run
// at a time works with a data folder.
var turns sync.Mutex

// turn asks the order of the tickets whether the job may start with its plan. An empty state means that it
// may, and then the log says so before anybody else can ask. other says that the planner may make another plan.
func (j *job) turn(ctx context.Context, other bool) (string, error) {
	if !j.queued {
		return "", nil
	}
	j.queued = false
	if j.route.Holds() { // before the start is in the log, or each look at a job that still waits would be an event
		if q, err := j.overlap(ctx); err != nil {
			return "failed", err
		} else if q != nil {
			return j.wait(heldBy(q), true)
		}
	}
	turns.Lock()
	defer turns.Unlock()
	recs, err := j.log.Records()
	if err != nil {
		return "failed", err
	}
	s, err := order.MayStart(recs, j.cfg, time.Now(), j.ticket.Key, j.ticket.Labels, planAreas(j.plan))
	if err != nil {
		return "failed", err
	}
	if len(s.Waits) > 0 {
		end := " " + inOrder
		if s.Person {
			end = byPerson
		}
		return j.wait(s.Reason()+end, !s.Person)
	}
	// Work that a drain left goes on: it belongs to this plan, and a conflict is solved like any other.
	if why := s.Outdated(); why != "" && other && len(j.untaken()) == 0 {
		return replan, outdated{why}
	}
	if err := j.free(); err != nil {
		return "failed", err
	}
	if err := j.claim(); err != nil {
		return "failed", err
	}
	return "", nil
}

// planAreas returns the areas of a plan.
func planAreas(p contract.Plan) (all []string) {
	for _, c := range p.Changes {
		all = append(all, areas(c.Repo, c.Files)...)
	}
	return all
}

// outdated says which merge changed files of a plan that has not started.
type outdated struct{ why string }

func (o outdated) Error() string { return o.why }

// renew drops the plan, so that the planner makes one for the newest code. Nothing was wrong with it, so it
// takes no try, and the planner is not told about it.
func (j *job) renew(old outdated) error {
	if err := j.free(); err != nil {
		return err
	}
	if err := j.record("replan", j.ticket.Key, map[string]any{"outdated": true, "cause": j.withheld(old.why)}); err != nil {
		return fmt.Errorf("the log does not take the new plan: %w", err)
	}
	j.kept, j.asked, j.claim = nil, "", nil
	return nil
}
