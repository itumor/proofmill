package results

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["results"] = command.Command{Help: "what became of the tickets [--days 30] [--project NAME] [--json], and what the project used today", Run: run}
}

func run(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("results", flag.ContinueOnError)
	days := fs.Int("days", 30, "tickets that began in the last days")
	project := fs.String("project", "", "only the tickets of this project, and what it used today (UTC)")
	asJSON := fs.Bool("json", false, "for a program: the numbers and every ticket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("results does not know %q", fs.Arg(0))
	}
	if *days < 1 || *days > 3650 {
		return errors.New("--days must be between 1 and 3650")
	}
	file := audit.File(e.Data)
	if _, err := os.Stat(file); err != nil { // an empty log would look like a valid answer
		return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
	}
	recs, err := audit.Read(file)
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
	if !*asJSON {
		r.Text(os.Stdout)
		return nil
	}
	jobs = slices.DeleteFunc(jobs, func(j *Job) bool {
		return j.Began.Before(r.Since) || *project != "" && !strings.EqualFold(j.Project, *project)
	})
	if jobs == nil {
		jobs = []*Job{}
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Report
		Note string `json:"note"`
		Jobs []*Job `json:"jobs"`
	}{r, Is, jobs})
}
