package memory

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

const benchHelp = "--with NEW.yaml --max-usd N --out DIR [--max-runs 40] [--dry-run] [job...]"

func init() {
	command.All["replay"] = command.Command{Help: "run past jobs once with the settings of today and once with a changed file, and save both for results compare; opens no request " + benchHelp, Run: bench}
}

// side is one of the two versions of the settings. Its folder is a data folder of its own.
type side struct {
	name string // of the settings, for people
	desk        // its Config is this version, and its log is the one in dir
	dir  string
}

// benchmark does past jobs again. live works on a copy of the log, so nothing here reaches the real one.
type benchmark struct {
	live  desk
	data  string // the real data folder, only to see whether somebody stopped the factory
	tmp   string
	out   string
	sides [2]*side
	say   io.Writer
}

func bench(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the error says it
	with, out := fs.String("with", "", ""), fs.String("out", "", "")
	runs, dry := fs.Int("max-runs", 2*results.Few, ""), fs.Bool("dry-run", false, "")
	usd := 0.0
	fs.Func("max-usd", "", func(s string) (err error) {
		if usd, err = strconv.ParseFloat(s, 64); err != nil || !(usd > 0) || math.IsInf(usd, 0) { // this way NaN is refused too
			return errors.New("it must be an amount in US dollars, such as 12.50")
		}
		return nil
	})
	names, err := command.Parse(fs, args)
	if err != nil {
		return err
	}
	if *with == "" || *out == "" || usd == 0 {
		return errors.New("usage: replay " + benchHelp)
	}
	if *runs < 2 {
		return errors.New("--max-runs must be at least 2, because each job runs once with each version")
	}
	now, err := config.Load(*with, config.ChangesFile(e.Data)) // the changes of the panel count for both versions
	if err != nil {
		return err
	}
	now.Unsafe = e.Config.Unsafe
	for name, c := range map[string]*config.Config{"the settings of today": e.Config, *with: now} {
		if p := c.Problems(); len(p) > 0 {
			return fmt.Errorf("%s: the config has problems: %s", name, p[0])
		}
	}
	b, done, err := newBenchmark(e, now, *with, *out, os.Stdout)
	if err != nil {
		return err
	}
	defer done()
	return b.run(ctx, names, *runs, usd, *dry)
}

func newBenchmark(e command.Env, now *config.Config, name, out string, say io.Writer) (b *benchmark, done func(), err error) {
	log, err := os.ReadFile(audit.File(e.Data))
	if err != nil { // an empty log would look like a factory without jobs
		return nil, nil, fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
	}
	if old, err := os.ReadDir(out); err == nil && len(old) > 0 {
		return nil, nil, fmt.Errorf("%s is not empty, and a replay writes only into a new folder", out)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	tmp, remove, err := scratch.Dir("proofmill-bench-")
	if err != nil {
		return nil, nil, err
	}
	done = func() { remove() }
	b = &benchmark{data: e.Data, tmp: tmp, out: out, say: say}
	if err = os.WriteFile(audit.File(tmp), log, 0o600); err == nil {
		b.live.Session, err = afterwards.Open(command.Env{Config: e.Config, Data: tmp, Actor: e.Actor, Role: e.Role})
	}
	if err != nil {
		done()
		return nil, nil, err
	}
	b.sides = [2]*side{{name: "the settings of today", dir: filepath.Join(out, "old")}, {name: name, dir: filepath.Join(out, "new")}}
	b.sides[0].Config, b.sides[1].Config = e.Config, now
	return b, done, nil
}

// errSpent ends a benchmark whose money is used up. It is no failure.
var errSpent = errors.New("--max-usd or usd_per_day is used up")

func (b *benchmark) run(ctx context.Context, names []string, runs int, usd float64, dry bool) error {
	todo, err := b.pick(ctx, names, runs/2)
	if err != nil {
		return err
	}
	if len(todo) == 0 {
		return errors.New("no past job can be replayed")
	}
	log, err := audit.Open(audit.File(b.tmp))
	if err != nil {
		return err
	}
	today, _, err := log.Today()
	if err != nil {
		return err
	}
	left := min(usd, b.live.Config.Limit("usd_per_day")-today)
	b.announce(todo, max(left, 0), left < usd)
	if dry {
		fmt.Fprintln(b.say, "Nothing ran, because of --dry-run.")
		return nil
	}
	if left <= 0 {
		return errors.New("the budget of today (usd_per_day) is used up, so nothing ran")
	}
	for _, s := range b.sides {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return err
		}
		if s.Session, err = afterwards.Open(command.Env{Config: s.Config, Data: s.dir, Actor: b.live.Actor, Role: b.live.Role}); err != nil {
			return err
		}
	}

	var both []string // the jobs that have a result with each version
	bad, spent := 0, 0.0
	var stop error
jobs:
	for _, r := range todo {
		for _, s := range b.sides { // in turns, so that a slow change of a model hits both
			if stop = errors.Join(ctx.Err(), control.Check(b.data)); stop != nil {
				break jobs
			}
			if left-spent <= 0 {
				stop = errSpent
				break jobs
			}
			why, used, err := b.do(ctx, s, r, left-spent)
			spent += used
			switch {
			case errors.Is(err, errSpent) || errors.Is(err, audit.ErrLimit):
				stop = err
				break jobs
			case err != nil && ctx.Err() != nil:
				stop = ctx.Err()
				break jobs
			case err != nil: // no verdict is no failure of the version, and a pair needs both
				fmt.Fprintf(b.say, "%s with %s: no verdict, so neither file has it: %s\n", results.Plain(r.Ticket.Key), s.name, results.Plain(err.Error()))
				bad++
				continue jobs
			case why != "":
				fmt.Fprintf(b.say, "%s with %s: failed: %s\n", results.Plain(r.Ticket.Key), s.name, results.Plain(why))
			default:
				fmt.Fprintf(b.say, "%s with %s: passed\n", results.Plain(r.Ticket.Key), s.name)
			}
		}
		both = append(both, r.Ticket.Key)
	}

	fmt.Fprintf(b.say, "\nUsed %.2f US dollars. %d of %d jobs have a result with both versions.\n", spent, len(both), len(todo))
	if stop != nil {
		fmt.Fprintf(b.say, "It stopped early: %v\n", stop)
	}
	if errors.Is(stop, errSpent) {
		stop = nil
	}
	if len(both) == 0 {
		return errors.Join(stop, errors.New("no job has a result with both versions, so there is nothing to compare"))
	}
	var files []string
	for _, s := range b.sides {
		file := s.dir + ".json"
		if err := results.Save(file, s.dir, s.Config, both); err != nil {
			return errors.Join(stop, err)
		}
		files = append(files, quoted(file))
	}
	if len(both) < results.Few {
		fmt.Fprintln(b.say, few(len(both)))
	}
	fmt.Fprintf(b.say, "Compare them, which costs nothing. A person decides:\n\nproofmill results compare %s\n", strings.Join(files, " "))
	if bad > 0 {
		stop = errors.Join(stop, fmt.Errorf("%d of %d jobs gave no verdict", bad, len(todo)))
	}
	return stop
}

func few(n int) string {
	return fmt.Sprintf("That is a small sample: %d of the %d jobs that a comparison needs, so results compare will say \"not enough data\".", n, results.Few)
}

// quoted makes a path one word of a shell.
func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// guards names every check of a version.
func guards(c *config.Config) (out []string) {
	for _, port := range judges {
		if f := c.Feature(port); f.On {
			for _, name := range f.Names() {
				out = append(out, port+" ("+name+")")
			}
		}
	}
	return out
}

// judges are the features whose checks a change has to pass, in the order of the router.
var judges = []string{"tests", "deeper_checks", "review_agent"}

// announce says what would run, before anything costs money.
func (b *benchmark) announce(todo []replay, left float64, today bool) {
	fmt.Fprintf(b.say, "Replays %d past jobs, each once with the settings of today and once with %s: %d runs, for at most %.2f US dollars", len(todo), b.sides[1].name, 2*len(todo), left)
	if today {
		fmt.Fprint(b.say, ", which is what usd_per_day leaves for today")
	}
	fmt.Fprintln(b.say, ".\nIt opens no request, merges nothing, and changes no setting, log, ticket or branch.")
	for _, r := range todo {
		fmt.Fprintf(b.say, "  %s in %s from %.12s\n", results.Plain(r.Ticket.Key), r.Repo, r.Base)
	}
	was, is := guards(b.sides[0].Config), guards(b.sides[1].Config)
	fmt.Fprintf(b.say, "Checks today: %s\nChecks with %s: %s\n", strings.Join(was, ", "), b.sides[1].name, strings.Join(is, ", "))
	if gone := slices.DeleteFunc(slices.Clone(was), func(s string) bool { return slices.Contains(is, s) }); len(gone) > 0 {
		fmt.Fprintf(b.say, "Careful: %s does not have %s. More passed jobs can come from that alone, and say nothing about the changes.\n", b.sides[1].name, strings.Join(gone, ", "))
	}
	if len(todo) < results.Few {
		fmt.Fprintln(b.say, few(len(todo)))
	}
	fmt.Fprintln(b.say)
}

// pick returns the jobs to do again: those with a name, or the newest ones of the log.
func (b *benchmark) pick(ctx context.Context, names []string, most int) (todo []replay, err error) {
	recs, err := audit.Read(audit.File(b.tmp))
	if err != nil {
		return nil, err
	}
	named := len(names) > 0
	if !named {
		for _, j := range results.Of(recs, b.live.Config, time.Now()) {
			if j.Past() {
				names = append(names, j.Key)
			}
		}
	}
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("the job %s is there twice", name)
		}
		if len(todo) == most {
			if named {
				fmt.Fprintf(b.say, "--max-runs is enough for %d of the %d jobs, so the others are left out: %s\n", most, len(names), results.Plain(strings.Join(names[i:], ", ")))
			}
			break
		}
		r, err := b.origin(ctx, recs, name)
		if err != nil && (named || ctx.Err() != nil) { // before anything costs money
			return nil, fmt.Errorf("%s cannot be replayed: %w", name, err)
		} else if err != nil {
			fmt.Fprintf(b.say, "%s is left out: %s\n", results.Plain(name), results.Plain(err.Error()))
			continue
		}
		todo = append(todo, r)
	}
	return todo, nil
}

// to returns the desk for a repo, with the first route that leads there.
func (d desk) to(repo string) (desk, error) {
	d.route = slices.IndexFunc(d.Config.Routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, repo) })
	if d.route < 0 {
		return d, fmt.Errorf("no route leads to %s", repo)
	}
	d.env = d.RouteEnv(d.route)
	var err error
	d.forge, err = router.Forge(d.env)
	return d, err
}

// origin finds what a past job started from: its ticket, its checks and the commit.
func (b *benchmark) origin(ctx context.Context, recs []audit.Record, key string) (r replay, err error) {
	var plan struct{ Plan contract.Plan }
	at := ""
	for _, x := range recs {
		if x.Job == key && x.Action == "plan" {
			plan.Plan = contract.Plan{}
			if err := json.Unmarshal(x.Detail, &plan); err != nil {
				return r, err
			}
			at = x.At
		}
	}
	if at == "" {
		return r, audit.Missing(recs, key, "plan")
	}
	if n := len(plan.Plan.Changes); n != 1 {
		return r, fmt.Errorf("its plan changes %d repos, and a replay can do one", n)
	}
	repo := plan.Plan.Changes[0].Repo
	d, err := b.live.to(repo)
	if err != nil {
		return r, err
	}
	if !slices.ContainsFunc(b.sides[1].Config.Routes, func(x config.Route) bool { return slices.Contains(x.To.Repos, repo) }) {
		return r, fmt.Errorf("no route of %s leads to %s", b.sides[1].name, repo)
	}
	if err := d.Allowed(d.env, key, "start"); err != nil { // the settings of today say who may spend money
		return r, err
	}
	from, err := d.Before(ctx, d.forge, repo, key)
	if err != nil {
		return r, err
	}
	r = replay{Repo: repo, Base: from.Commit, Ticket: from.Ticket, Checks: from.Plan.ChecksOf(repo)}
	if len(r.Checks) == 0 {
		return r, errors.New("its plan has no checks")
	}
	if r.Base == "" { // not merged, and the log does not name the commit
		r.Base, err = b.then(ctx, d.forge, repo, at)
	}
	if err == nil && !commit.MatchString(r.Base) {
		err = errors.New("nobody knows the commit that it started from")
	}
	return r, err
}

// then returns the newest commit that the default branch had at a time. ponytail: by the dates of the commits,
// which a rebase merge can keep from before; the log would have to name the commit of a job to be exact.
func (b *benchmark) then(ctx context.Context, f ports.Forge, repo, at string) (string, error) {
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(b.tmp, "repo-"+strings.ReplaceAll(repo, "/", "-"))
	if _, err := os.Stat(dir); err != nil {
		base, err := f.Base(ctx, repo)
		if err != nil {
			return "", err
		}
		url, env, _ := f.Remote(repo)
		if _, err := patch.Git(ctx, b.tmp, env, nil, "clone", "--quiet", "--bare", "--no-tags", "--single-branch", "--branch", base, "--", url, dir); err != nil {
			return "", err
		}
	}
	sha, err := patch.Git(ctx, dir, nil, nil, "rev-list", "-1", "--first-parent", "--before="+when.UTC().Format(time.RFC3339), "HEAD")
	return strings.TrimSpace(string(sha)), err
}

// do does one job with one version and writes the result to the log of that version. why is empty when the job
// passed. An error means that there is no verdict.
func (b *benchmark) do(ctx context.Context, s *side, r replay, left float64) (why string, used float64, err error) {
	key := r.Ticket.Key
	// The money of this run is a limit of its settings, so the meter, the sandbox and the proxy all know it.
	c := *s.Config
	c.Limits = maps.Clone(c.Limits)
	if c.Limits == nil {
		c.Limits = config.Limits{}
	}
	own := s.Config.Limit("usd_per_run")
	limit := min(own, left)
	c.Limits["usd_per_run"], c.Limits["usd_per_day"] = limit, math.Inf(1) // the budget of the day is a part of left
	d := s.desk
	d.Config = &c
	if d, err = d.to(r.Repo); err != nil {
		return "", 0, err
	}
	_, _, secrets := d.forge.Remote(r.Repo)
	if err := errors.Join(d.Record("gate.start", key, ports.Decision{Allow: true, Reason: "a replay"}),
		d.Record("plan", key, map[string]any{"plan": contract.Plan{Changes: []contract.Change{{Repo: r.Repo}}}, "ticket": r.Ticket})); err != nil {
		return "", 0, err
	}

	watched, done := d.Watch(ctx, key, 1)
	defer done()
	dir := filepath.Join(b.tmp, "run")
	defer os.RemoveAll(dir)
	var lessons []ports.Lesson
	memory, on, err := ports.One[ports.Memory](d.env, "memory")
	if err == nil && on {
		lessons, err = memory.Recall(watched, r.Repo, r.Ticket)
	}
	if err == nil {
		var u contract.Usage
		why, u, err = d.once(watched, r, lessons, dir, judges...)
		if stop := audit.Settle(watched, u); stop != nil {
			err = stop
		}
	}
	if stop := audit.Limit(watched); stop != nil {
		err = stop // and not the program that it killed
	}
	recs, bad := audit.Read(audit.File(s.dir))
	if bad != nil {
		return "", 0, bad
	}
	for _, x := range recs {
		var spend audit.Spend
		if x.Job == key && x.Action == "usage" && json.Unmarshal(x.Detail, &spend) == nil {
			used += spend.Usage.USD
		}
	}
	if errors.Is(err, audit.ErrLimit) && used > limit {
		if left <= own {
			return "", used, errSpent
		}
		why, err = err.Error(), nil // a real job ends like this too
	}
	end := func(state, reason string) error {
		return d.Record("job."+state, key, map[string]any{"result": map[string]string{"reason": reason}})
	}
	switch {
	case err != nil:
		reason := patch.Hide(err.Error(), secrets)
		if errors.Is(err, audit.ErrLimit) {
			return "", used, errors.Join(err, end("failed", reason))
		}
		return "", used, errors.Join(errors.New(reason), end("failed", reason))
	case why != "":
		why = patch.Hide(why, secrets)
		return why, used, end("refused", why)
	}
	return "", used, errors.Join(d.Record("round", key, map[string]string{"repo": r.Repo}), end("checked", ""))
}
