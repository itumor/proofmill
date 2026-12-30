package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/router"
)

func init() {
	command.All["timeline"] = command.Command{Help: "print what happened to a job that broke, as a draft for a postmortem; files nothing <job>", Run: timeline}
}

// event is one line of a timeline, with what belongs to it below.
type event struct {
	at    time.Time
	text  string
	below []string
}

// timeline prints the merges, the checks after them and the reverts of one job. It only reads the audit log.
func timeline(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: proofmill timeline <job>")
	}
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil {
		return err
	}
	events, broke, err := eventsOf(recs, args[0])
	if err != nil {
		return err
	}
	if !broke {
		return audit.Missing(recs, args[0], "broken record")
	}
	printTimeline(os.Stdout, args[0], events)
	return nil
}

func printTimeline(w io.Writer, key string, events []event) {
	fmt.Fprintf(w, "Timeline of job %s, from the audit log, times in UTC\n\n", key)
	for _, e := range events {
		fmt.Fprintf(w, "%s  %s\n", e.at.UTC().Format(time.RFC3339), e.text)
		for _, line := range e.below {
			fmt.Fprintln(w, "    "+line)
		}
	}
	fmt.Fprintln(w, "\nThis is a draft. A person writes the cause and the impact. Nothing was filed or sent.")
}

// eventsOf returns the events of a job in time order, and whether one of them is a broken merge.
func eventsOf(recs []audit.Record, key string) (events []event, broke bool, err error) {
	merged := map[string]int{} // address of a request to its place in events
	for _, r := range recs {
		if r.Job != key {
			continue
		}
		state, check := strings.CutPrefix(r.Action, "after.")
		if !check && r.Action != "request.state" && r.Action != "revert" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil {
			return nil, false, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		e := event{at: at}
		switch {
		case check:
			var x Seen
			if err := json.Unmarshal(r.Detail, &x); err != nil {
				return nil, false, fmt.Errorf("audit record %d: %w", r.Seq, err)
			}
			broke = broke || state == "broken"
			e.text, e.below = "check   "+clean(x.Repo)+" is "+clean(state), x.evidence()
		case r.Action == "revert":
			var x struct {
				Reverts   []Reverted
				Reason    string
				Error     string
				Practised bool
			}
			if err := json.Unmarshal(r.Detail, &x); err != nil {
				return nil, false, fmt.Errorf("audit record %d: %w", r.Seq, err)
			}
			e.text = "revert  asked for"
			if x.Practised {
				e.text += ", as a planned exercise"
			}
			if x.Reason != "" {
				e.below = append(e.below, "reason: "+clean(x.Reason))
			}
			for _, d := range x.Reverts {
				if d.URL != "" {
					e.below = append(e.below, "draft for "+clean(d.Repo)+": "+clean(d.URL))
				} else {
					e.below = append(e.below, "no draft for "+clean(d.Repo)+": "+clean(d.Skipped))
				}
			}
			if x.Error != "" {
				e.below = append(e.below, "it stopped with an error: "+clean(x.Error))
			}
		default:
			var x Followed
			if err := json.Unmarshal(r.Detail, &x); err != nil {
				return nil, false, fmt.Errorf("audit record %d: %w", r.Seq, err)
			}
			if x.State != "merged" {
				continue
			}
			e.text = "merge   " + clean(x.Repo) + "  " + clean(x.URL)
			if x.Reverts {
				e.text += "  (a revert)"
			}
			if !x.MergedAt.IsZero() {
				e.at = x.MergedAt
			}
			if i, twice := merged[x.URL]; twice { // the log can name one merge again, maybe with its time only now
				if !x.MergedAt.IsZero() {
					events[i] = e
				}
				continue
			}
			merged[x.URL] = len(events)
		}
		events = append(events, e)
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.at.Compare(b.at) })
	return events, broke, nil
}

// evidence is what the factory saw at a look after a merge.
func (x Seen) evidence() (out []string) {
	if x.Reason != "" {
		out = append(out, "reason: "+clean(x.Reason))
	}
	for _, s := range x.Signals {
		word := "not ok"
		if s.OK {
			word = "ok"
		}
		out = append(out, clean(s.Kind)+" "+word+": "+clean(s.Detail))
	}
	if x.Commit != "" {
		out = append(out, "commit: "+clean(x.Commit))
	}
	if x.Link != "" {
		out = append(out, "checks: "+clean(x.Link))
	}
	if x.Before != "" {
		out = append(out, "checks of the commit before: "+clean(x.Before))
	}
	if x.Log != "" {
		out = append(out, "end of the log of the failed checks:")
		for line := range strings.Lines(x.Log) {
			out = append(out, "| "+router.Visible(strings.TrimRight(line, "\r\n")))
		}
	}
	return out
}

// clean makes one line of a text of others, which cannot move the cursor of a terminal.
func clean(s string) string { return oneLine(router.Visible(s)) }
