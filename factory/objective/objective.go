// Package objective shows the success checks that a ticket names and what the factory recorded for them.
// It runs no check and decides nothing: whether a goal is met is a person's decision.
package objective

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/intake"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
)

func init() {
	command.All["objective"] = command.Command{Help: "KEY: print the success checks of a ticket and what was recorded for them; only reads, and runs no check",
		Run: func(_ context.Context, e command.Env, args []string) error {
			if len(args) != 1 || strings.HasPrefix(args[0], "-") {
				return errors.New("objective needs the key of one ticket, and nothing else")
			}
			return show(os.Stdout, e, args[0])
		}}
}

// unrecorded is the result of a check that no attempt has recorded.
const unrecorded = "not recorded"

// states are the results of a check, in the order in which they are shown. A log may hold no other.
var states = []string{"passed", "failed", "skipped", unrecorded}

// Check is one success check of the plan in one repo.
type Check struct{ Repo, Name, Command, Result string }

// Goal is what the log holds about the aim of one ticket.
type Goal struct {
	Title, Expected string
	Checks          []Check
	Refused         []string // the repos whose last attempt was refused, also when its checks passed
}

// attempt is what a round of the writer left in the log.
type attempt struct {
	Repo, Refused string
	Evidence      []contract.Evidence
}

// Of reads the newest plan of a job and the last attempt in each of its repos. ok is false when the log has
// no plan of the job.
func Of(recs []audit.Record, key string) (g Goal, ok bool) {
	var plan contract.Plan
	last := map[string]attempt{}
	var before map[string]attempt // an update from the target branch began
	for _, r := range recs {
		if r.Job != key {
			continue
		}
		switch r.Action {
		case "plan":
			var d struct {
				Plan   contract.Plan
				Ticket struct{ Title string }
			}
			if json.Unmarshal(r.Detail, &d) != nil {
				continue // written by another version
			}
			plan, g.Title, ok = d.Plan, d.Ticket.Title, true
			clear(last) // those were attempts at an older plan
		case "round":
			var a attempt
			if json.Unmarshal(r.Detail, &a) == nil {
				last[a.Repo] = a
			}
		case "conflict.found":
			before = maps.Clone(last)
		case "conflict.kept": // the update was given up, and the request is what it was
			if before != nil {
				last, before = before, nil
			}
		}
	}
	g.take(plan, last)
	return g, ok
}

func (g *Goal) take(p contract.Plan, last map[string]attempt) {
	g.Expected = p.ExpectedResult
	var repos []string
	for _, c := range p.Changes {
		if !slices.Contains(repos, c.Repo) {
			repos = append(repos, c.Repo)
		}
		if last[c.Repo].Refused != "" && !slices.Contains(g.Refused, c.Repo) {
			g.Refused = append(g.Refused, c.Repo)
		}
	}
	if len(repos) == 0 {
		repos = []string{""} // a check counts also when the plan does not say what to change
	}
	for _, k := range p.AcceptanceChecks {
		of := repos
		if k.Repo != "" {
			of = []string{k.Repo}
		}
		for _, repo := range of {
			g.Checks = append(g.Checks, Check{repo, k.Name, k.Command, result(last[repo].Evidence, repo, k.Name)})
		}
	}
}

// result is what an attempt recorded for a check. A check can run twice, alone and together with the other
// repos, and then the worse result counts.
func result(evidence []contract.Evidence, repo, name string) string {
	worst := unrecorded
	for _, e := range evidence {
		if e.Name != "plan: "+name && e.Name != ports.OfRepo(repo, name) {
			continue
		}
		switch {
		case e.Result == "failed":
			return "failed"
		case e.Result == "skipped", e.Result == "passed" && worst == unrecorded:
			worst = e.Result
		}
	}
	return worst
}

func (g Goal) count(state string) (n int) {
	for _, c := range g.Checks {
		if c.Result == state {
			n++
		}
	}
	return n
}

func show(w io.Writer, e command.Env, key string) error {
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	source, change := "the audit log", ""
	g, ok := Of(recs, key)
	if ok {
		jobs := results.Of(recs, e.Config, time.Now())
		if i := slices.IndexFunc(jobs, func(j *results.Job) bool { return j.Key == key }); i >= 0 {
			change = jobs[i].Outcome.Text()
		}
	} else {
		t, p, err := intake.FromFile(e.Config, key)
		if errors.Is(err, ports.ErrNotFound) {
			return fmt.Errorf("%w, and %w", audit.Missing(recs, key, "plan"), err)
		}
		if err != nil {
			return err
		}
		source, change, g.Title = "the ticket file, because the audit log shows no plan of it", "none yet", t.Title
		if p != nil {
			g.take(*p, nil)
		}
	}
	line := func(s string) string { return strings.Join(strings.Fields(results.Plain(s)), " ") }
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\nread from: %s\nchange: %s\n", line(key), line(g.Title), source, cmp.Or(change, "unknown"))
	if g.Expected != "" {
		fmt.Fprintf(&b, "expected: %s\n", line(g.Expected))
	}
	if len(g.Checks) == 0 {
		b.WriteString("objective: unknown, because the ticket names no success check\n")
		_, err = io.WriteString(w, b.String())
		return err
	}
	fmt.Fprintf(&b, "success checks: %d", len(g.Checks))
	for _, s := range states {
		fmt.Fprintf(&b, ", %s: %d", s, g.count(s))
	}
	b.WriteString("\n")
	repos := slices.ContainsFunc(g.Checks, func(c Check) bool { return c.Repo != g.Checks[0].Repo })
	for _, c := range g.Checks {
		repo := ""
		if repos {
			repo = line(c.Repo) + ": "
		}
		fmt.Fprintf(&b, "  %-12s  %s%s = %s\n", c.Result, repo, line(c.Name), line(c.Command))
	}
	for _, repo := range g.Refused {
		fmt.Fprintf(&b, "The last attempt in %s was refused, also if checks passed.\n", line(repo))
	}
	b.WriteString("These are the results of the last attempt in each repo. A person decides whether the objective is reached.\n")
	_, err = io.WriteString(w, b.String())
	return err
}
