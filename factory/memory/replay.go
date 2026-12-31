package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

const replays = 3 // of each kind; the contract asks for at least three

// Judged is the result for one lesson.
type Judged struct {
	Lesson   string         `json:"lesson"`
	With     []bool         `json:"with"`
	Without  []bool         `json:"without"`
	Decision string         `json:"decision"`
	Reason   string         `json:"reason"`
	URL      string         `json:"url,omitempty"` // the request that removes it
	Usage    contract.Usage `json:"usage"`
}

// replayAll does each lesson's job again, with and without the lesson. A lesson that does not help
// leads to a draft request that removes it. A person decides.
func replayAll(ctx context.Context, e command.Env, repo string, only []string, show func(any, error) error) error {
	d, err := open(e, repo, "")
	if err != nil {
		return err
	}
	tmp, remove, err := scratch.Dir("proofmill-replay-")
	if err != nil {
		return err
	}
	defer remove()
	files, _, err := read(ctx, d.forge, d.store, repo, tmp)
	if err != nil {
		return err
	}
	todo, err := pick(names(files), repo, only)
	if err != nil {
		return err
	}
	bad := 0
	for _, name := range todo {
		res, err := d.judge(ctx, repo, name, files, tmp)
		if err != nil {
			// No verdict is no reason to remove a lesson.
			_, _, secrets := d.forge.Remote(repo)
			if err := d.Record("lesson.unjudged", "", map[string]string{"lesson": name, "reason": patch.Hide(err.Error(), secrets)}); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			bad++
			continue
		}
		if err := show(res, d.Record("lesson.judged", "", res)); err != nil {
			return err
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d lessons could not be judged", bad)
	}
	return ctx.Err()
}

// pick returns the lessons to judge. A name that no lesson has must not look like a clean replay.
func pick(all []string, repo string, only []string) ([]string, error) {
	if len(only) == 0 {
		return all, nil
	}
	var known []string
	for _, name := range all {
		if path.Base(name) == only[0] {
			return []string{name}, nil
		}
		known = append(known, path.Base(name))
	}
	return nil, fmt.Errorf("%s has no lesson %q on the default branch, only: %s", repo, only[0], strings.Join(known, ", "))
}

func (d desk) judge(ctx context.Context, repo, name string, files []ports.Lesson, tmp string) (Judged, error) {
	out := Judged{Lesson: name}
	// The replays of one lesson may cost as much as the same number of jobs.
	ctx, done := d.Watch(ctx, "lesson:"+path.Base(name), 2*replays)
	defer done()
	i := slices.IndexFunc(files, func(f ports.Lesson) bool { return f.Path == replayFile(name) })
	if i < 0 {
		return out, errors.New("it has no replay file")
	}
	var r replay
	dec := json.NewDecoder(bytes.NewReader([]byte(files[i].Text)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return out, fmt.Errorf("its replay file: %w", err)
	}
	r.Checks = contract.Plan{AcceptanceChecks: r.Checks}.ChecksOf(repo)
	if r.Repo != repo || !commit.MatchString(r.Base) || len(r.Checks) == 0 {
		return out, errors.New("its replay file needs this repo, a commit and checks")
	}
	var with, without []ports.Lesson
	place := 0 // among the lessons that a job gets
	for _, f := range files {
		why := problem(f.Text, nil)
		if strings.HasSuffix(f.Path, ".md") && why == "" {
			if place++; f.Path == name && place > maxLessons {
				why = fmt.Sprintf("there are more than %d lessons", maxLessons)
			}
		}
		switch {
		case !strings.HasSuffix(f.Path, ".md"):
		case f.Path == name && why != "":
			return out, errors.New("no job gets it: " + why)
		case f.Path == name:
			with = append(with, f)
		case why == "" && len(without) < maxLessons-1: // a job never gets more
			with, without = append(with, f), append(without, f)
		}
	}
	for n := range replays {
		for _, kind := range []struct {
			lessons []ports.Lesson
			out     *[]bool
		}{{with, &out.With}, {without, &out.Without}} { // in turns, so that a slow change of a model hits both
			dir := filepath.Join(tmp, fmt.Sprintf("%s-%d-%d", path.Base(name), n, len(kind.lessons)))
			why, used, err := d.once(ctx, r, kind.lessons, dir, "tests")
			out.Usage = out.Usage.Add(used)
			if limit := audit.Settle(ctx, used); limit != nil {
				err = limit
			}
			if err != nil {
				return out, err
			}
			*kind.out = append(*kind.out, why == "")
		}
	}
	var err error
	if out.Decision, out.Reason, err = d.keep.Judge(ctx, name, out.With, out.Without); err != nil || out.Decision != "remove" {
		return out, err
	}
	var text string
	for _, f := range files {
		if f.Path == name {
			text = f.Text
		}
	}
	state := ""
	out.URL, state, err = d.request(ctx, change{branch: branchOf("forget", name), title: "Remove a lesson that does not help " + repo,
		body: "Replays of the job of this lesson: " + out.Reason + ".\n\n" + afterwards.Fence(text), remove: []string{name, replayFile(name)}})
	if state != "" {
		out.Reason += "; a person " + state + " the request to remove it before"
	}
	return out, err
}

// once does the job in the way the router does: plan, worker in the sandbox, patch, checks of these ports.
// It is the first try of a job, without a repair. An error means that nothing was learned; otherwise failed
// says why the job failed, and is empty when it passed.
func (d desk) once(ctx context.Context, r replay, lessons []ports.Lesson, dir string, from ...string) (failed string, used contract.Usage, err error) {
	planner, ok, err := ports.One[ports.Planner](d.env, "plan")
	if err != nil || !ok {
		return "", used, errors.Join(errors.New("no planner"), err)
	}
	box, ok, err := ports.One[ports.Sandbox](d.env, "sandbox")
	if err != nil || !ok {
		return "", used, errors.Join(errors.New("no sandbox"), err)
	}
	models, ok, err := ports.One[ports.Models](d.env, "model_choice")
	if err != nil || !ok {
		return "", used, errors.Join(errors.New("no model choice"), err)
	}
	var checks []ports.Check
	for _, port := range from {
		list, err := ports.Get[ports.Check](d.env, port)
		if err != nil || port == "tests" && len(list) == 0 {
			return "", used, errors.Join(errors.New("feature tests is off, so a replay proves nothing"), err)
		}
		checks = append(checks, list...)
	}
	writer := box
	if command, ok := strings.CutPrefix(d.env.Route.Engine, "exec:"); ok {
		if writer, err = ports.NewEngine(d.env, command); err != nil {
			return "", used, err
		}
	}
	list, err := packs.Load(d.Config.Dir, d.env.Route.Pack)
	if err != nil {
		return "", used, err
	}
	role, err := d.Config.Writer(r.Ticket.Labels)
	if err != nil {
		return err.Error(), used, nil // the router refuses such a job too
	}

	p, u, err := planner.Plan(ctx, ports.PlanIn{Ticket: r.Ticket, Repos: []string{r.Repo}, Lessons: lessons, Base: r.Base})
	used = used.Add(u)
	if err != nil {
		return "", used, err
	}
	if err := contract.ValidatePlan(p); err != nil {
		return "the plan is not valid: " + err.Error(), used, nil
	}
	if len(p.Changes) != 1 || p.Changes[0].Repo != r.Repo {
		return "the plan does not change " + r.Repo + " alone", used, nil
	}
	p.AcceptanceChecks = r.Checks
	model := "" // the role in models of the profile that the plan names; a label counts more
	if p.Profile != "" && role == "writer" {
		if model, err = d.Config.ProfileRole(p.Profile); err != nil {
			return err.Error(), used, nil
		}
	}
	w, err := models.Worker(cmp.Or(model, role))
	if err != nil {
		return "", used, err
	}

	clone, tree := filepath.Join(dir, "clone"), filepath.Join(dir, "result", "tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		return "", used, err
	}
	url, env, secrets := d.forge.Remote(r.Repo)
	if _, err := patch.Git(ctx, dir, env, nil, "clone", "--quiet", "--no-tags", "--", url, clone); err != nil {
		return "", used, err
	}
	if _, err := patch.Git(ctx, clone, nil, nil, "checkout", "--quiet", "--detach", r.Base); err != nil {
		return "", used, err
	}
	hidden, err := router.Hide(ctx, d.Config, clone)
	if err != nil {
		return "", used, err
	}
	o, err := writer.Run(ctx, ports.Run{Image: w.Image, Repo: r.Repo, Source: clone, Plan: p, Ticket: r.Ticket, Guide: hidden.Guide(packs.Text(list, "write")),
		Command: w.Command, Role: role, ModelRole: model, Result: tree, Limits: d.Config.WorkerLimits()})
	used = used.Add(o.Usage)
	if err != nil {
		return "", used, err
	}
	if o.ExitCode != 0 {
		return fmt.Sprintf("the worker ended with exit code %d", o.ExitCode), used, nil
	}
	if err := hidden.Restore(ctx, tree); err != nil {
		return "", used, err
	}
	diff, err := patch.Diff(ctx, clone, tree)
	if err != nil {
		return "", used, err
	}
	if _, err := patch.Apply(ctx, clone, diff, p.Changes[0].Files, secrets); err != nil {
		return err.Error(), used, nil // refused: that is a failed job, not a failed replay
	}
	var before []contract.Evidence
	passed := false
	for _, c := range checks {
		ev, u, err := c.Check(ctx, ports.CheckIn{Job: r.Ticket.Key, Ticket: r.Ticket, Plan: p, Repo: r.Repo, Clone: clone, Patch: diff,
			Packs: d.env.Route.Pack, Image: w.Image, WriterModel: w.Model, Sandbox: box, Models: models, Before: before})
		used = used.Add(u)
		if err != nil {
			return "", used, err
		}
		if i := slices.IndexFunc(ev, func(e contract.Evidence) bool { return e.Result == "failed" }); i >= 0 {
			return fmt.Sprintf("the check %q failed", ev[i].Name), used, nil
		}
		for _, e := range ev {
			mine := slices.ContainsFunc(r.Checks, func(c contract.Check) bool { return c.Name == e.Name })
			if e.Result != "passed" && (mine || e.Result != "skipped") {
				return "", used, fmt.Errorf("the check %q gave no verdict", e.Name)
			}
			passed = passed || e.Result == "passed"
		}
		before = append(before, ev...)
	}
	if !passed {
		return "", used, errors.New("no check gave a verdict")
	}
	return "", used, nil
}
