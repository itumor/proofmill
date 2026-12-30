package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/router"
)

func init() {
	command.All["drift"] = command.Command{Help: "list the resources that a Terraform or OpenTofu plan in JSON form changes; applies nothing <plan>", Run: driftOf}
}

// errOld is no answer about drift: the plan was made before the code that it should be compared with.
var errOld = errors.New("the plan is old")

// driftOf prints what differs from the code in one plan file. It runs no Terraform and needs no credentials.
func driftOf(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: proofmill drift <plan>, a file with the output of terraform show -json or tofu show -json")
	}
	recs, err := audit.Read(audit.File(e.Data))
	if err != nil {
		return err
	}
	return printDrift(os.Stdout, args[0], newestMerge(recs, ""))
}

func printDrift(w io.Writer, file string, newest Followed) error {
	p, list, err := driftIn(file, newest)
	if errors.Is(err, errOld) {
		fmt.Fprintln(w, "Old plan, so it says nothing about drift: "+age(p, newest)+". Make a new plan.")
	}
	if err != nil {
		return err
	}
	if newest.MergedAt.IsZero() {
		fmt.Fprintln(w, "The log of the factory knows no merge, so nobody checked whether this plan is old.")
	}
	if len(list) == 0 {
		fmt.Fprintln(w, "No resource differs from the code.")
		return nil
	}
	fmt.Fprintf(w, "Resources that differ from the code: %d\n", len(list))
	for _, d := range list {
		fmt.Fprintln(w, "  "+d.String())
	}
	fmt.Fprintln(w, "Nothing was applied. A person approves the plan, and the pipeline of the owner applies it.")
	return nil
}

// driftIn reads a plan file. With errOld it also returns the plan, for its age.
func driftIn(file string, newest Followed) (plan, []differs, error) {
	body, err := os.ReadFile(file)
	if err != nil {
		return plan{}, nil, err
	}
	p, err := readPlan(body)
	switch {
	case err != nil:
		return plan{}, nil, fmt.Errorf("%s: %w", file, err)
	case !newest.MergedAt.IsZero() && !p.Timestamp.After(newest.MergedAt):
		return p, nil, errOld
	case p.Errored: // it lists only what came before the error
		return plan{}, nil, errors.New("the plan ended with an error, so it does not show every resource")
	}
	return p, p.drift(), nil
}

func age(p plan, newest Followed) string {
	made := "it does not say when it was made"
	if !p.Timestamp.IsZero() {
		made = "it was made at " + p.Timestamp.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s, and the newest merge in %s was at %s", made, oneLine(router.Visible(newest.Repo)), newest.MergedAt.UTC().Format(time.RFC3339))
}

// String is one line. The names come from a file of somebody else.
func (d differs) String() string {
	s := oneLine(router.Visible(d.Address))
	if len(d.Outside) > 0 {
		s += "  changed outside the code: " + oneLine(router.Visible(strings.Join(d.Outside, ", ")))
	}
	if len(d.Planned) > 0 {
		s += "  planned: " + oneLine(router.Visible(strings.Join(d.Planned, ", ")))
	}
	return s
}

// newestMerge returns the newest merged request of a repo, or of all repos when it is empty. When the forge did
// not say the time of the merge, the time of the record counts.
func newestMerge(recs []audit.Record, repo string) (newest Followed) {
	for _, r := range recs {
		var q Followed
		if r.Action != "request.state" || json.Unmarshal(r.Detail, &q) != nil || q.State != "merged" || repo != "" && q.Repo != repo {
			continue
		}
		if q.MergedAt.IsZero() {
			q.MergedAt, _ = time.Parse(time.RFC3339Nano, r.At)
		}
		if q.MergedAt.After(newest.MergedAt) {
			newest = q
		}
	}
	return newest
}

// DriftLines says for each plan file in after_merge.targets what differs from the code now. Without such a
// target it says nothing. An address is not asked, because this has to work without a network.
func DriftLines(c *config.Config, data string) (lines []string) {
	targets, err := targetsOf(c.Feature("after_merge"))
	if err != nil || !c.Feature("after_merge").On {
		return nil // the watch after a merge names the mistake
	}
	recs, broken := audit.Read(audit.File(data))
	for _, repo := range slices.Sorted(maps.Keys(targets)) {
		for _, t := range targets[repo] {
			if t.Kind != "terraform_state" || strings.HasPrefix(t.Ref, "https://") || strings.HasPrefix(t.Ref, "http://") {
				continue
			}
			file := t.Ref
			if !filepath.IsAbs(file) {
				file = filepath.Join(c.Dir, file)
			}
			lines = append(lines, "drift of "+repo+": "+driftLine(file, newestMerge(recs, repo), broken))
		}
	}
	return lines
}

// named is how many resources one line of doctor names.
const named = 10

func driftLine(file string, newest Followed, broken error) string {
	if broken != nil {
		return "not known, because the audit log cannot be read"
	}
	p, list, err := driftIn(file, newest)
	switch {
	case errors.Is(err, errOld):
		return "not known, because the plan is old: " + age(p, newest)
	case err != nil:
		return "not known: " + oneLine(router.Visible(err.Error()))
	}
	of := "a plan that does not say when it was made"
	if !p.Timestamp.IsZero() {
		of = "the plan of " + p.Timestamp.UTC().Format(time.RFC3339)
	}
	unsure := ""
	if newest.MergedAt.IsZero() {
		unsure = " (no merge is known, so nobody checked whether the plan is old)"
	}
	if len(list) == 0 {
		return "none in " + of + unsure
	}
	var names []string
	for _, d := range list[:min(len(list), named)] {
		names = append(names, oneLine(router.Visible(d.Address)))
	}
	if more := len(list) - named; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	what := "1 resource differs"
	if len(list) > 1 {
		what = fmt.Sprintf("%d resources differ", len(list))
	}
	return fmt.Sprintf("%s from the code in %s: %s", what, of, strings.Join(names, ", ")) + unsure
}
