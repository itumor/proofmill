package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

// suspect is a merged request of a job that came before its first failure.
type suspect struct {
	Followed
	at time.Time // of the merge, or of its record when the forge did not say it
}

// suspects prints the merges of a job before its first broken record. It only reads the audit log.
func suspects(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: proofmill suspects <job>")
	}
	key := args[0]
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil {
		return err
	}
	list, broke, at, err := suspectsOf(recs, key)
	if err != nil {
		return err
	}
	if at.IsZero() {
		fmt.Printf("There is no suspect: job %q has no broken record.\n", key)
		return audit.Missing(recs, key, "broken record")
	}
	when := at.UTC().Format(time.RFC3339)
	if len(list) == 0 {
		fmt.Printf("There is no suspect: the log knows no merge of job %q before it broke at %s.\n", key, when)
		return audit.Missing(recs, key, "merge before its first broken record")
	}
	fmt.Printf("Job %s was first seen broken in %s at %s. Merged before that, newest first:\n", key, broke.Repo, when)
	for _, s := range list {
		note := ""
		if s.Reverts {
			note = "  (a revert)"
		}
		fmt.Printf("  %s  %s  %s%s\n", s.at.UTC().Format(time.RFC3339), s.Repo, s.URL, note)
	}
	fmt.Println("This is only a hint: the order in time can point at the wrong change. Read the changes before you revert one.")
	fmt.Printf("For what happened after that, see proofmill timeline %s.\n", key)
	return nil
}

// suspectsOf returns the merges of a job before its first broken record, newest first, with that
// record and its time. The time is zero when the job has no such record.
func suspectsOf(recs []audit.Record, key string) (list []suspect, broke Seen, at time.Time, err error) {
	for _, r := range recs {
		if r.Job != key || r.Action != "request.state" && r.Action != "after.broken" {
			continue
		}
		written, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil {
			return nil, broke, at, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		if r.Action == "after.broken" {
			if !at.IsZero() {
				continue
			}
			if err := json.Unmarshal(r.Detail, &broke); err != nil {
				return nil, broke, at, fmt.Errorf("audit record %d: %w", r.Seq, err)
			}
			at = written
			continue
		}
		s := suspect{at: written}
		if err := json.Unmarshal(r.Detail, &s.Followed); err != nil {
			return nil, broke, at, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		if s.State != "merged" {
			continue
		}
		if !s.MergedAt.IsZero() {
			s.at = s.MergedAt
		}
		i := slices.IndexFunc(list, func(o suspect) bool { return o.URL == s.URL })
		if i < 0 {
			list = append(list, s)
		} else if list[i].MergedAt.IsZero() && !s.MergedAt.IsZero() {
			list[i] = s // the forge says the time only now
		}
	}
	// All records come first, because a merge can be recorded after the failure that it came before.
	list = slices.DeleteFunc(list, func(s suspect) bool { return !s.at.Before(at) })
	slices.Reverse(list) // of two merges at the same time, the one that was recorded last comes first
	slices.SortStableFunc(list, func(a, b suspect) int { return b.at.Compare(a.at) })
	return list, broke, at, nil
}
