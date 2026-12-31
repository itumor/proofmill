package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/ports"
)

const afterLabel = "after:"

// afterKeys returns the tickets that these labels name, each one once.
func afterKeys(labels []string) (keys []string) {
	for _, l := range labels {
		if len(l) < len(afterLabel) || !strings.EqualFold(l[:len(afterLabel)], afterLabel) {
			continue
		}
		key := strings.TrimSpace(l[len(afterLabel):])
		if !slices.ContainsFunc(keys, func(k string) bool { return strings.EqualFold(k, key) }) {
			keys = append(keys, key)
		}
	}
	return keys
}

// after lets the ticket wait for those that its labels name. An empty state means that it may start.
// Labels are not part of the print, so the ledger must not keep the answer: every run asks again.
func (j *job) after(ctx context.Context) (string, error) {
	var keys []string
	if j.cfg.Feature("after_labels").On {
		keys = afterKeys(j.ticket.Labels)
	}
	if len(keys) == 0 && j.asked == "" {
		return "", nil
	}
	last, begun, err := j.answered()
	if err != nil {
		return "failed", err
	}
	state, err := j.depends(ctx, keys)
	switch {
	case state == "" && last != "":
		j.asked = "" // the log shows the wait, so what a person or the policy said before it is news again
	case state == "waiting" || state == "refused":
		j.open, j.named = true, true
		j.res.Again = state == "waiting"
		j.settled = !begun && last == state+" "+err.Error()
	}
	return state, err
}

// answered returns the last end of this ticket in the log when an after label gave it, and otherwise an
// empty text. begun says that the ticket got past its labels since then.
func (j *job) answered() (last string, begun bool, err error) {
	recs, err := j.log.Records()
	if err != nil {
		return "", false, err
	}
	for _, r := range slices.Backward(recs) {
		if r.Job != j.ticket.Key {
			continue
		}
		if r.Action == "gate.start" {
			begun = true
		}
		state, ended := strings.CutPrefix(r.Action, "job.")
		if !ended && !strings.HasPrefix(r.Action, "approval.") { // both change what results shows
			continue
		}
		var d struct {
			Result Result
			After  bool
		}
		if ended {
			if err := json.Unmarshal(r.Detail, &d); err != nil {
				return "", false, err
			}
		}
		if d.After {
			last = state + " " + d.Result.Reason
		}
		return last, begun, nil
	}
	return "", begun, nil
}

// depends looks up each of keys. A refusal goes before a wait, because no wait ends it.
func (j *job) depends(ctx context.Context, keys []string) (string, error) {
	var open []string
	for _, key := range keys {
		if key == "" {
			return "refused", fmt.Errorf("refused: the label %s names no ticket", afterLabel)
		}
		if strings.EqualFold(key, j.ticket.Key) {
			return "refused", fmt.Errorf("refused: %s has the label %s%s, so it would wait for itself", j.ticket.Key, afterLabel, key)
		}
		in, ok := j.Intake.(ports.Finder)
		if !ok {
			return "refused", fmt.Errorf("refused: %s has the label %s%s, but the intake of this route cannot look up a ticket", j.ticket.Key, afterLabel, key)
		}
		var other ports.Found
		err := j.attempt(ctx, "start", func() (err error) { other, err = in.FindTicket(ctx, key); return })
		if errors.Is(err, ports.ErrNotFound) {
			return "refused", fmt.Errorf("refused: %s has the label %s%s, but the tracker of this route knows no ticket %s", j.ticket.Key, afterLabel, key, key)
		} else if err != nil {
			return "failed", fmt.Errorf("cannot look up %s, which the label %s%s names: %w", key, afterLabel, key, err)
		}
		if other.Closed {
			continue
		}
		merged := false
		if err := j.attempt(ctx, "start", func() (err error) { merged, err = j.merged(ctx, other.Key); return }); err != nil {
			return "failed", fmt.Errorf("cannot look for a merged request of %s: %w", other.Key, err)
		}
		if merged {
			continue
		}
		if slices.ContainsFunc(afterKeys(other.Labels), func(k string) bool { return strings.EqualFold(k, j.ticket.Key) }) {
			return "refused", fmt.Errorf("refused: %s and %s wait for each other, so take the %s label away from one of them", j.ticket.Key, other.Key, afterLabel)
		}
		open = append(open, other.Key)
	}
	if len(open) > 0 {
		return "waiting", errors.New("waits for " + strings.Join(open, " and "))
	}
	return "", nil
}

// merged says whether a request of the ticket key is merged. Another route of the same tracker may have
// worked on it, so its repos count too, as long as the forge is the same.
func (j *job) merged(ctx context.Context, key string) (bool, error) {
	repos := slices.Clone(j.route.To.Repos)
	for _, r := range j.cfg.Routes {
		if r.From.Connection == j.route.From.Connection && r.To.Connection == j.route.To.Connection {
			repos = append(repos, r.To.Repos...)
		}
	}
	slices.Sort(repos)
	for _, repo := range slices.Compact(repos) {
		base, err := j.forge.Base(ctx, repo)
		if errors.Is(err, ports.ErrNotFound) {
			return false, ports.Final(fmt.Errorf("the forge has no repo %s, or does not show it: %v", repo, err)) // not a missing request
		} else if err != nil {
			return false, err
		}
		q, err := j.forge.Find(ctx, repo, base, branchOf(key))
		if errors.Is(err, ports.ErrNotFound) {
			continue
		} else if err != nil {
			return false, err
		}
		s, err := j.forge.State(ctx, repo, q.ID)
		if s.State == "merged" { // the CI does not matter here, and the token may not be allowed to read it
			return true, nil
		}
		if err != nil && s.State == "" && !errors.Is(err, ports.ErrNotFound) {
			return false, err
		}
	}
	return false, nil
}
