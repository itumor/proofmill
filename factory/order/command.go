package order

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/results"
)

func init() {
	command.All["order"] = command.Command{Help: "print which tickets wait for each other, why, and which would start next; only reads. A project with orchestrate starts its jobs in this order | --past: how many merge conflicts of the log this order would have avoided",
		Run: func(_ context.Context, e command.Env, args []string) error {
			return run(os.Stdout, e, args, time.Now())
		}}
}

func run(w io.Writer, e command.Env, args []string, now time.Time) error {
	fs := flag.NewFlagSet("order", flag.ContinueOnError)
	past := fs.Bool("past", false, "compare the tickets of the whole log, and count the merge conflicts that the order would have avoided")
	words, err := command.Parse(fs, args)
	if err != nil {
		return err
	}
	if err := command.None(words); err != nil {
		return err
	}
	file := audit.File(e.Data)
	if _, err := os.Stat(file); err != nil { // an empty log would look like a valid answer
		return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
	}
	recs, err := audit.Read(file)
	if err != nil {
		return err
	}
	var text string
	if *past {
		p, err := Look(recs, e.Config, now)
		if err != nil {
			return err
		}
		text = p.String()
	} else {
		o, err := Make(recs, e.Config, now)
		if err != nil {
			return err
		}
		if w := control.Watching(e.Data); w != nil {
			o.Places = w.Places
		}
		text = o.String()
	}
	_, err = io.WriteString(w, text)
	return err
}

// page collects lines. Keys and files come from tickets, so each line is cleaned as a whole.
type page struct{ strings.Builder }

func (p *page) line(format string, a ...any) {
	p.WriteString(results.Plain(fmt.Sprintf(format, a...)) + "\n")
}

func (o *Order) String() string {
	var p page
	working := 0
	if len(o.Underway) > 0 {
		p.line("Under way:")
	}
	for _, t := range o.Underway {
		if t.Running {
			working++
			p.line("  %s works", t.Key)
		} else {
			p.line("  %s has an open request", t.Key)
		}
	}
	p.line("Would start next (%d of %d places are free):", max(o.Parallel-working, 0), o.Parallel)
	if len(o.Next) == 0 {
		p.line("  none")
	}
	for _, t := range o.Next {
		p.line("  %s", t.facts())
	}
	if len(o.Ready) > 0 {
		p.line("Ready, and waits for a free place:")
	}
	for _, t := range o.Ready {
		p.line("  %s", t.facts())
	}
	if o.Places != nil && len(o.Places.Waits) > 0 {
		p.line("Waits for a place now (%s):", o.Places.Who())
		for _, w := range o.Places.Waits {
			p.line("  %s", w.Text())
		}
	}
	if len(o.Waiting) > 0 {
		p.line("Waiting:")
	}
	for _, t := range o.Waiting {
		p.waits(t)
	}
	if len(o.Pairs) > 0 {
		p.line("One after the other, in either order:")
	}
	for _, x := range o.Pairs {
		p.line("  %s and %s: %s (%s)", x.A, x.B, x.Why, Files)
	}
	if len(o.NoPlan) > 0 {
		p.line("Without a place in the order:")
	}
	for _, t := range o.NoPlan {
		p.waits(t)
		p.line("  %s: no plan yet", t.Key)
	}
	if len(o.Starts) == 0 {
		p.line("This only informs. It changes no start.")
	} else {
		p.line("Jobs start in this order in: %s.", strings.Join(o.Starts, ", "))
	}
	return p.Builder.String()
}

func (p *page) waits(t Ticket) {
	for _, w := range t.Waits {
		who := w.For
		if who == "" {
			who = "a person"
		}
		p.line("  %s waits for %s: %s (%s)", t.Key, who, w.Why, w.Source)
	}
}

// facts says what gave the ticket its place.
func (t Ticket) facts() string {
	s := fmt.Sprintf("%s: needed by %d, files in its plan: %d", t.Key, t.NeededBy, t.Size)
	if t.Passed > 0 {
		s += fmt.Sprintf(", passed over: %d", t.Passed)
	}
	return s
}

func (x *Past) String() string {
	var p page
	p.line("Tickets with a plan: %d. With a merge conflict: %d, and %d conflicts in all.", x.Planned, x.Tickets, x.Conflicts)
	p.line("The order would have kept apart %d of these %d tickets, and avoided %d of the %d conflicts.", x.Apart, x.Tickets, x.Avoided, x.Conflicts)
	for _, l := range x.Lines {
		p.line("  %s", l)
	}
	return p.Builder.String()
}
