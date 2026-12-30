package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
)

// Draft writes a lesson from the cause of a stop and the checks that failed last. It returns "" for a
// job that did not stop. It only reads: nothing is recorded, and nobody uses the text before a person
// proposed and merged it.
func Draft(e command.Env, job string) (string, error) {
	s, err := afterwards.Open(e)
	if err != nil {
		return "", err
	}
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil {
		return "", err
	}
	jobs := results.Of(recs, e.Config, time.Now())
	i := slices.IndexFunc(jobs, func(j *results.Job) bool { return j.Key == job })
	if i < 0 {
		return "", audit.Missing(recs, job, "run")
	}
	if jobs[i].Outcome != results.Stopped {
		return "", nil
	}
	text := fmt.Sprintf("# Job %s stopped\n\n- Cause: %s (%s)\n", job, jobs[i].Cause.Text, jobs[i].Cause.Group)
	for _, name := range failed(recs, job) {
		text += "- Check that failed last: " + name + "\n"
	}
	text += "\nBefore you plan a similar change, say in the plan how it avoids this.\n"

	var secrets []string // of every route, because the draft names no repo yet
	for i := range e.Config.Routes {
		env := s.RouteEnv(i)
		env.Settings = e.Config.Feature("memory").Settings
		f, err := router.Forge(env)
		if err != nil {
			return "", err
		}
		_, _, own := f.Remote(store(env))
		secrets = append(secrets, own...)
	}
	if why := problem(text, secrets); why != "" {
		return "", errors.New("refused: " + why)
	}
	return text, nil
}

// failed names the checks that did not pass in the last round of each repo, under the newest plan and in
// the newest run. A person or a model chose the names in a plan, often with the words of the ticket, so
// such a check has only its number here.
func failed(recs []audit.Record, job string) []string {
	last := map[string][]string{}
	var planned []contract.Check
	tried := false // since the last end of a run
	for _, r := range recs {
		if r.Job != job {
			continue
		}
		var d struct {
			Repo, CI string
			Evidence []contract.Evidence
			Plan     contract.Plan
		}
		json.Unmarshal(r.Detail, &d) // what does not fit stays empty
		switch r.Action {
		case "gate.start":
			clear(last)
		case "plan":
			clear(last)
			planned = d.Plan.AcceptanceChecks
		case "ci":
			last[d.Repo], tried = nil, true
			if d.CI == "failed" {
				last[d.Repo] = []string{"`CI of the forge`"}
			}
		case "round":
			last[d.Repo], tried = nil, true
			for _, x := range d.Evidence {
				if x.Result != "passed" && x.Result != "skipped" {
					last[d.Repo] = append(last[d.Repo], shown(x.Name, d.Repo, planned))
				}
			}
		default:
			if strings.HasPrefix(r.Action, "job.") {
				if !tried { // a limit can end a run before its first gate
					clear(last)
				}
				tried = false
			}
		}
	}
	out := slices.Concat(slices.Collect(maps.Values(last))...)
	slices.Sort(out)
	return slices.Compact(out)
}

func shown(name, repo string, planned []contract.Check) string {
	i := slices.IndexFunc(planned, func(c contract.Check) bool {
		return (c.Repo == "" || c.Repo == repo) && (name == c.Name || name == "plan: "+c.Name || name == ports.OfRepo(repo, c.Name))
	})
	switch {
	case i >= 0:
		return fmt.Sprintf("number %d of the plan", i+1)
	case strings.HasPrefix(name, "plan: ") || strings.HasPrefix(name, "plan of "):
		return "one of the plan"
	}
	return "`" + strings.ReplaceAll(strings.Join(strings.Fields(name), " "), "`", "'") + "`"
}
