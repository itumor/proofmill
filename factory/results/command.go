package results

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

func init() {
	command.All["results"] = command.Command{Help: "what became of the tickets [--days 30] [--project NAME] [--target 0.05] [--json], and what the project used today | --by version: the numbers for each setup of the factory, and whether it does better than the one before | compare OLD.json NEW.json: which version of a workflow passes more [--max-usd N] [--min 20]", Run: run}
	command.All["roadmap"] = command.Command{Help: "print a roadmap in Markdown: next, in progress and shipped [--days 30]", Run: roadmap}
	command.All["proof"] = command.Command{Help: "print one page that says what the audit log proves about a job <job> [--json]", Run: proof}
	command.All["dark"] = command.Command{Help: "check <project>: say for each condition whether the project is ready to run without people, and what to do; only reads, and fails unless all are met", Run: dark}
}

func run(_ context.Context, e command.Env, args []string) error {
	if len(args) > 0 && args[0] == "compare" {
		return compare(args[1:])
	}
	fs := flag.NewFlagSet("results", flag.ContinueOnError)
	days := fs.Int("days", 30, "tickets that began in the last days")
	project := fs.String("project", "", "only the tickets of this project, and what it used today (UTC)")
	asJSON := fs.Bool("json", false, "for a program: the numbers and every ticket")
	target := targetFlag(fs)
	byVersion := false
	fs.Func("by", "group the tickets by `version`: the setup of the factory with which they ran", func(s string) error {
		if s != "version" {
			return errors.New("it can only be version")
		}
		byVersion = true
		return nil
	})
	if err := parse(fs, args, days); err != nil {
		return err
	}
	if byVersion && *target >= 0 {
		return errors.New("--target is about all tickets together, so it does not go with --by")
	}
	recs, err := records(e.Data)
	if err != nil {
		return err
	}
	now := time.Now()
	jobs := Of(recs, e.Config, now)
	r := Sum(jobs, now, *days, *project)
	if *project != "" {
		today := Spent(recs, now, *project)
		r.Today = &today
	}
	if *project != "" && r.Tickets == 0 && r.Today.USD == 0 {
		known := []string{Unknown}
		for _, x := range e.Config.Routes {
			known = append(known, Name(x))
		}
		if !slices.ContainsFunc(known, func(n string) bool { return strings.EqualFold(n, *project) }) {
			return fmt.Errorf("there is no project %q, only: %s", *project, strings.Join(known[1:], "; "))
		}
	}
	if byVersion {
		v := ByVersion(jobs, now, *days, *project)
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(v)
		}
		v.Text(os.Stdout)
		return nil
	}
	if !*asJSON {
		r.Text(os.Stdout)
		if b := r.budget(*target, jobs, recs); b != nil {
			fmt.Printf("\n%s\n", b)
		}
		return nil
	}
	jobs = slices.DeleteFunc(jobs, func(j *Job) bool {
		return j.Began.Before(r.Since) || *project != "" && !strings.EqualFold(j.Project, *project)
	})
	if jobs == nil {
		jobs = []*Job{}
	}
	return r.encode(os.Stdout, r.budget(*target, jobs, recs), jobs)
}

// encode writes the numbers and every ticket for a program. compare reads it.
func (r Report) encode(w io.Writer, b *Budget, jobs []*Job) error {
	return json.NewEncoder(w).Encode(struct {
		Report
		Budget *Budget `json:"broken_target,omitempty"`
		Note   string  `json:"note"`
		Jobs   []*Job  `json:"jobs"`
	}{r, b, Is, jobs})
}

// Save writes what `results --json` prints for the jobs of a data folder to a new file, only for these keys.
func Save(file, data string, c *config.Config, keys []string) error {
	recs, err := records(data)
	if err != nil {
		return err
	}
	now := time.Now()
	jobs := slices.DeleteFunc(Of(recs, c, now), func(j *Job) bool { return !slices.Contains(keys, j.Key) })
	if len(jobs) != len(keys) {
		return fmt.Errorf("the log in %s has %d of %d jobs", data, len(jobs), len(keys))
	}
	var b bytes.Buffer
	if err := Sum(jobs, now, 30, "").encode(&b, nil, jobs); err != nil {
		return err
	}
	return os.WriteFile(file, b.Bytes(), 0o600)
}

// parse reads the flags of a command that looks at the last days.
func parse(fs *flag.FlagSet, args []string, days *int) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s does not know %q", fs.Name(), fs.Arg(0))
	}
	if *days < 1 || *days > 3650 {
		return errors.New("--days must be between 1 and 3650")
	}
	return nil
}

// records reads the audit log of a data folder.
func records(data string) ([]audit.Record, error) {
	file := audit.File(data)
	if _, err := os.Stat(file); err != nil { // an empty log would look like a valid answer
		return nil, fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
	}
	return audit.Read(file)
}
