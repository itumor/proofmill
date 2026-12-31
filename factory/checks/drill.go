package checks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

func init() {
	command.All["drill"] = command.Command{Help: "<project>: plant a mistake in its newest merged change and say which check catches it; opens nothing", Run: drillCommand}
}

// The kinds of mistakes.
const (
	turned    = "turned comparison"
	unchecked = "removed error check"
	removed   = "removed line"
)

// Mistake is what a drill planted. The lines are those of the merged change.
type Mistake struct {
	Kind string `json:"kind"`
	File string `json:"file"`
	Line int    `json:"line"`
	To   int    `json:"to"`
}

func (m Mistake) String() string { return fmt.Sprintf("%s in %s:%d", m.Kind, m.File, m.Line) }

// Drill is the result of one drill and the detail of the record "drill".
type Drill struct {
	Project  string      `json:"project"`
	Repo     string      `json:"repo"`
	Request  string      `json:"request"`
	Commit   string      `json:"commit"` // the state of the repo in which the mistake was planted
	Mistake  Mistake     `json:"mistake"`
	Result   string      `json:"result"`              // caught, missed, review skipped
	CaughtBy string      `json:"caught_by,omitempty"` // the name of the test or check, or "review"
	Note     string      `json:"note,omitempty"`
	Steps    []drillStep `json:"steps"` // what judged the mistake, in this order

	job   string
	usage contract.Usage
}

// unasked is the result when no check caught the mistake and a review did not take place.
const unasked = "review skipped"

type drillStep struct {
	Name   string `json:"name"`
	Result string `json:"result"`
}

func (d Drill) report() string {
	result := "nobody caught it"
	switch d.Result {
	case "caught":
		result = "caught by " + d.CaughtBy
	case unasked:
		result = "the review was skipped, and nothing before it caught the mistake"
	}
	lines := []string{"change: " + d.job + " " + d.Request, "commit: " + d.Repo + " " + d.Commit, "mistake: " + d.Mistake.String(), "result: " + result}
	if d.Note != "" {
		lines = append(lines, "note: "+d.Note)
	}
	return clean(strings.Join(append(lines, "cost: "+cost(d.usage)), "\n"))
}

// drill holds what one drill works with. Of the forge it calls only what reads.
type drill struct {
	env     ports.Env
	log     *audit.Log
	actor   string
	project string
	forge   ports.Forge
	box     ports.Sandbox
	models  ports.Models
	proof   []ports.Check // tests and deeper checks: they have to pass without the mistake
	review  []ports.Check
	pick    func(n int) int // a number from 0 to n-1
}

func drillCommand(ctx context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: proofmill drill <project>")
	}
	if !e.Config.Feature("audit").On {
		return errors.New("feature audit is off, and a drill takes the change from the audit log")
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	var names []string
	route := -1
	for i, r := range e.Config.Routes {
		name := results.Name(r)
		names = append(names, strconv.Quote(name))
		if route < 0 && strings.EqualFold(name, args[0]) {
			route = i
		}
	}
	if route < 0 {
		return fmt.Errorf("no project is called %q, only: %s", args[0], strings.Join(names, ", "))
	}
	d := drill{log: log, actor: e.Actor, project: results.Name(e.Config.Routes[route]), pick: rand.IntN}
	d.env = ports.Env{Config: e.Config, Route: e.Config.Routes[route], Data: filepath.Join(e.Data, e.Config.Folder(route)),
		Record: func(action, job string, detail any) error {
			_, err := log.Append(e.Actor, action, job, detail)
			return err
		}}
	if d.forge, err = router.Forge(d.env); err != nil {
		return err
	}
	// Not the folder of the route: the sandbox of a factory that runs now holds it.
	own := d.env
	own.Data = e.Data
	var ok bool
	if d.box, ok, err = ports.One[ports.Sandbox](own, "sandbox"); err != nil || !ok {
		return errors.Join(errors.New("a drill needs a sandbox"), err)
	}
	if d.models, ok, err = ports.One[ports.Models](own, "model_choice"); err != nil || !ok {
		return errors.Join(errors.New("a drill needs the model choice"), err)
	}
	for _, port := range []string{"tests", "deeper_checks", "review_agent"} { // the order of a job
		list, err := ports.Get[ports.Check](own, port)
		if err != nil {
			return err
		}
		if port == "review_agent" {
			d.review = list
		} else {
			d.proof = append(d.proof, list...)
		}
	}
	if len(d.proof)+len(d.review) == 0 {
		return errors.New("tests, deeper checks and review are off, so nothing can catch a mistake")
	}
	res, err := d.run(ctx, recs)
	if err != nil {
		return errors.New(patch.Hide(err.Error(), d.secrets())) // a git server can repeat what it was sent
	}
	fmt.Println(res.report())
	switch res.Result {
	case "caught":
		return nil
	case unasked:
		return errors.New("the review was skipped, so nobody knows whether it would catch the mistake")
	}
	return errors.New("the checks of this project missed the mistake")
}

func (d drill) secrets() (out []string) {
	for _, repo := range d.env.Route.To.Repos {
		_, _, s := d.forge.Remote(repo)
		out = append(out, s...)
	}
	return out
}

// landed is a merged request of the project, as the audit log knows it.
type landed struct {
	job, repo, url string
	at             time.Time
	ticket         contract.Ticket
	plan           contract.Plan
	reviews        []contract.Evidence // of the last round before the merge that refused nothing
}

// merges returns the merged changes of the project that a drill can use, the newest first. A change
// that was taken back is not among them, whether the forge shows that or a person reported it.
func (d drill) merges(recs []audit.Record) []landed {
	mine := map[string]bool{}
	for _, j := range results.Of(recs, d.env.Config, time.Now()) {
		mine[j.Key] = strings.EqualFold(j.Project, d.project)
	}
	type planned struct {
		Ticket contract.Ticket `json:"ticket"`
		Plan   contract.Plan   `json:"plan"`
	}
	type round struct {
		at      time.Time
		reviews []contract.Evidence
	}
	plans, found, back := map[string]planned{}, map[string]landed{}, map[string]bool{}
	rounds, reported := map[string][]round{}, map[string]bool{}
	for _, r := range recs {
		if !mine[r.Job] {
			continue
		}
		switch r.Action {
		case "plan":
			var p planned // a field that is missing must not stay from the plan before
			if json.Unmarshal(r.Detail, &p) == nil {
				plans[r.Job] = p
			}
		case "autonomy.revert": // it names no repo; an exercise takes the change back as well
			reported[r.Job] = true
		case "round":
			var n struct {
				Repo     string              `json:"repo"`
				Refused  string              `json:"refused"`
				Evidence []contract.Evidence `json:"evidence"`
			}
			if json.Unmarshal(r.Detail, &n) != nil || n.Refused != "" {
				continue
			}
			at, _ := time.Parse(time.RFC3339Nano, r.At)
			key := r.Job + "\x00" + n.Repo
			rounds[key] = append(rounds[key], round{at, slices.DeleteFunc(n.Evidence, func(e contract.Evidence) bool { return e.Name != "review" })})
		case "request.state":
			var s struct {
				Repo     string    `json:"repo"`
				URL      string    `json:"url"`
				State    string    `json:"state"`
				MergedAt time.Time `json:"merged_at"`
				Reverts  bool      `json:"reverts"`
			}
			if json.Unmarshal(r.Detail, &s) != nil || s.State != "merged" || !slices.Contains(d.env.Route.To.Repos, s.Repo) {
				continue
			}
			if s.Reverts {
				back[r.Job+"\x00"+s.Repo] = true
				continue
			}
			if s.MergedAt.IsZero() {
				s.MergedAt, _ = time.Parse(time.RFC3339Nano, r.At)
			}
			old, again := found[s.URL]
			if again { // the plan of the first record is the one that was merged
				old.at = s.MergedAt
				found[s.URL] = old
				continue
			}
			p := plans[r.Job]
			m := landed{job: r.Job, repo: s.Repo, url: s.URL, at: s.MergedAt, ticket: p.Ticket, plan: p.Plan}
			for _, n := range rounds[r.Job+"\x00"+s.Repo] { // the merge can be older than its record
				if !n.at.After(s.MergedAt) {
					m.reviews = n.reviews
				}
			}
			found[s.URL] = m
		}
	}
	list := slices.Collect(maps.Values(found))
	list = slices.DeleteFunc(list, func(m landed) bool { return reported[m.job] || back[m.job+"\x00"+m.repo] })
	slices.SortFunc(list, func(a, b landed) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(a.url, b.url)) })
	return list
}

// unfit says why a change cannot be judged again alone, or "".
func (d drill) unfit(m landed) string {
	together, _ := d.env.Config.Feature("tests").Settings["together"].(bool)
	switch {
	case m.ticket.Key == "":
		return "the log does not hold its ticket"
	case !slices.ContainsFunc(m.plan.Changes, func(c contract.Change) bool { return c.Repo == m.repo }) || len(m.plan.ChecksOf(m.repo)) == 0:
		return "the log holds no plan with a check for its repo"
	case together && len(m.plan.Changes) > 1:
		return "its checks need all repos of the plan together"
	}
	return ""
}

// tries is how many merged changes a drill looks at before it gives up.
const tries = 20

// run plants one mistake in the newest change that fits and writes the result to the log.
func (d drill) run(ctx context.Context, recs []audit.Record) (Drill, error) {
	tmp, remove, err := scratch.Dir("proofmill-drill-")
	if err != nil {
		return Drill{}, err
	}
	defer remove()
	list := d.merges(recs)
	var skipped []string
	for i, m := range list[:min(len(list), tries)] {
		why := d.unfit(m)
		if why == "" {
			dir := filepath.Join(tmp, strconv.Itoa(i))
			c, commit, err := d.fetch(ctx, m, tmp, dir)
			if ctx.Err() != nil {
				return Drill{}, context.Cause(ctx)
			}
			if err == nil {
				var sites []site
				if sites, err = d.sites(ctx, c, tmp); err != nil {
					return Drill{}, err
				}
				if len(sites) > 0 {
					return d.judge(ctx, m, c, commit, sites)
				}
				err = errors.New("it has no changed Go line for a mistake")
			}
			why = err.Error()
			os.RemoveAll(dir)
		}
		skipped = append(skipped, m.job+" "+m.url+": "+why)
	}
	if len(skipped) == 0 {
		return Drill{}, fmt.Errorf("the audit log holds no merged change of %s", d.project)
	}
	return Drill{}, fmt.Errorf("no merged change of %s fits a drill:\n%s", d.project, strings.Join(skipped, "\n"))
}

// fetch clones the repo and stages the merged change on the commit that it was made for, as a job does.
func (d drill) fetch(ctx context.Context, m landed, tmp, dir string) (*change, string, error) {
	base, err := d.forge.Base(ctx, m.repo)
	if err != nil {
		return nil, "", err
	}
	url, env, _ := d.forge.Remote(m.repo)
	if _, err := git(ctx, tmp, env, nil, "clone", "--quiet", "--no-checkout", "--no-tags", "--branch", base, "--", url, dir); err != nil {
		return nil, "", err
	}
	from, to, err := d.span(ctx, m, dir, url, env)
	if err != nil {
		return nil, "", err
	}
	for _, args := range [][]string{{"checkout", "--quiet", "--detach", from}, {"read-tree", "--reset", "-u", to}} {
		if _, err := git(ctx, dir, nil, nil, args...); err != nil {
			return nil, "", err
		}
	}
	c, err := read(ctx, dir)
	return c, to, err
}

var (
	fullID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	digits = regexp.MustCompile(`^[0-9]+$`)
)

// span returns the commit that a merged request starts from and the one that it ends with.
func (d drill) span(ctx context.Context, m landed, dir, url string, env []string) (from, to string, err error) {
	say := func(args ...string) (string, error) {
		b, err := git(ctx, dir, nil, nil, args...)
		return strings.TrimSpace(string(b)), err
	}
	const head = "refs/" + proofmill.Name + "/drill"
	refs := []string{"refs/heads/" + proofmill.Name + "/" + m.job}
	id := path.Base(m.url)
	if digits.MatchString(id) { // GitHub, Gitea and GitLab keep the head of a request under these names
		refs = append([]string{"refs/pull/" + id + "/head", "refs/merge-requests/" + id + "/head"}, refs...)
	}
	for _, ref := range refs {
		if _, err := git(ctx, dir, env, nil, "fetch", "--quiet", "--no-tags", url, "+"+ref+":"+head); err == nil {
			if to, err = say("rev-parse", head); err != nil {
				return "", "", err
			}
			break
		}
	}
	var l ports.Landing
	if x, ok := d.forge.(interface {
		Landed(ctx context.Context, repo, id string) (ports.Landing, error)
	}); ok && digits.MatchString(id) {
		if l, err = x.Landed(ctx, m.repo, id); err != nil {
			return "", "", err
		}
	}
	if fullID.MatchString(l.Commit) && l.Commit != to {
		if _, err := say("merge-base", "--is-ancestor", l.Commit, "HEAD"); err == nil { // else the branch was written anew
			before, err := say("rev-parse", l.Commit+"^1")
			if err != nil || to == "" { // ponytail: without its head, a rebased request is its last commit only
				return before, l.Commit, err
			}
			if from, err = say("merge-base", before, to); err == nil && from != to {
				return from, to, nil
			}
		}
	}
	if to == "" {
		return "", "", errors.New("the forge does not give its commits any more")
	}
	if fullID.MatchString(l.Base) && l.Base != to {
		if _, err := say("merge-base", "--is-ancestor", l.Base, to); err == nil {
			return l.Base, to, nil
		}
	}
	if from, err = say("merge-base", "HEAD", to); err != nil || from != to { // a squash or a rebase
		return from, to, err
	}
	line, err := say("rev-list", "--first-parent", "--parents", "HEAD")
	if err != nil {
		return "", "", err
	}
	for l := range strings.SplitSeq(line, "\n") {
		if c := strings.Fields(l); len(c) > 2 && slices.Contains(c[2:], to) { // the merge commit
			from, err = say("merge-base", c[1], to)
			return from, to, err
		}
	}
	// A fast-forward. The first commit of the factory begins with the name of the job.
	line, err = say("log", "--first-parent", "-n", "50", "--format=%H %s", to)
	if err != nil {
		return "", "", err
	}
	first := ""
	for l := range strings.SplitSeq(line, "\n") {
		if id, subject, _ := strings.Cut(l, " "); strings.HasPrefix(subject, m.job+": ") {
			first = id
		}
	}
	if first == "" {
		return "", "", errors.New("nobody can tell its first commit")
	}
	from, err = say("rev-parse", first+"^1")
	return from, to, err
}

// judge runs the checks without the mistake, plants it, and runs them again up to the first that catches it.
func (d drill) judge(ctx context.Context, m landed, c *change, commit string, sites []site) (Drill, error) {
	out := Drill{Project: d.project, Repo: m.repo, Request: m.url, Commit: commit, Result: "missed", job: m.job}
	limit := d.env.Config.Limit
	// The colon keeps it out of the list of jobs.
	name := "drill:" + m.job
	ctx, done := audit.WatchProject(ctx, d.log, d.actor, name, d.project, limit("usd_per_run"), limit("usd_per_day"), limit("usd_per_project_day"))
	defer done()
	if err := audit.Limit(ctx); err != nil {
		return out, err
	}
	w, err := d.writer(m.plan)
	if err != nil {
		return out, err
	}
	if err := d.box.Ready(ctx, w.Image); err != nil {
		return out, err
	}
	plan := m.plan
	plan.AcceptanceChecks = plan.ChecksOf(m.repo)
	var before []contract.Evidence // of the checks that saw the same code, as the reviewer of a job gets it
	ask := func(check ports.Check) ([]contract.Evidence, error) {
		diff, err := git(ctx, c.clone, nil, nil, "diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD")
		if err != nil {
			return nil, err
		}
		ev, used, err := check.Check(ctx, ports.CheckIn{Job: name, Ticket: m.ticket, Plan: plan, Repo: m.repo, Clone: c.clone, Patch: diff,
			Packs: d.env.Route.Pack, Image: w.Image, WriterModel: w.Model, Sandbox: d.box, Models: d.models, Before: before})
		before = append(before, ev...)
		out.usage = out.usage.Add(used)
		stopped := audit.Limit(ctx) // it says more than "context canceled"
		if over := audit.Settle(ctx, used); stopped != nil || err == nil {
			err = cmp.Or(stopped, over)
		}
		return ev, err
	}
	for _, check := range d.proof {
		ev, err := ask(check)
		if err != nil {
			return out, fmt.Errorf("no verdict: %w", err)
		}
		if i := slices.IndexFunc(ev, bars); i >= 0 {
			return out, fmt.Errorf("no verdict: %s %s does not pass without a mistake: %s: %s", m.job, m.url, ev[i].Name, ev[i].Summary)
		}
	}

	before = nil
	s := d.choose(sites)
	out.Mistake = s.Mistake
	if err := c.plant(ctx, s); err != nil {
		return out, err
	}
	skipped := false
	step := func(check ports.Check, caught func(contract.Evidence) (ok bool, note string)) (bool, error) {
		ev, err := ask(check)
		if err != nil {
			return false, fmt.Errorf("no verdict on the %s: %w", s.Mistake, err)
		}
		for _, e := range ev {
			e.Name = patch.Hide(clean(e.Name), d.secrets())
			out.Steps = append(out.Steps, drillStep{e.Name, e.Result})
			if !bars(e) {
				// A reviewer that was asked leaves findings, also when a person has to decide about them.
				skipped = skipped || e.Name == "review" && e.Result == "skipped" && e.Findings == ""
				continue
			}
			if brokenBuild.MatchString(e.Log) { // the compiler caught it, and that says nothing about the checks
				return false, fmt.Errorf("no verdict: the code does not build with the %s", s.Mistake)
			}
			var ok bool
			if ok, out.Note = caught(e); ok {
				out.Result, out.CaughtBy = "caught", e.Name
				return true, nil
			}
		}
		return false, nil
	}
	found := false
	for _, check := range d.proof {
		if found, err = step(check, func(contract.Evidence) (bool, string) { return true, "" }); err != nil {
			return out, err
		} else if found {
			if err := c.restore(ctx, s.File); err != nil {
				return out, err
			}
			ev, err := ask(check)
			if err != nil {
				return out, fmt.Errorf("no verdict: %w", err)
			}
			if i := slices.IndexFunc(ev, bars); i >= 0 {
				return out, fmt.Errorf("no verdict: %s is flaky: without a mistake it passed once and failed once: %s", clean(ev[i].Name), clean(ev[i].Summary))
			}
			break
		}
	}
	earlier, known := s.objected(m.reviews)
	pointed := func(e contract.Evidence) (bool, string) {
		switch {
		case !s.pointed(e):
			return false, "the review refused the change, but no serious finding points to the mistake"
		case earlier:
			return false, "the review found fault with the same lines without the mistake too, so its finding does not count"
		case !known:
			return true, "the audit log does not show what the reviewer said without the mistake, so nobody knows whether it found fault with these lines before"
		}
		return true, ""
	}
	for _, check := range d.review {
		if found {
			break
		}
		if found, err = step(check, pointed); err != nil {
			return out, err
		}
	}
	if !found && skipped {
		out.Result = unasked
	}
	_, err = d.log.Append(d.actor, "drill", name, out)
	return out, err
}

// bars reports whether a piece of evidence holds a change back.
func bars(e contract.Evidence) bool { return e.Result != "passed" && e.Result != "skipped" }

// brokenBuild is narrower than unbuilt: a linter also prints a file with line and column, and that is a catch.
var brokenBuild = regexp.MustCompile(`(?m)^FAIL\s+\S+ \[(build|setup) failed\]$`)

// pointed reports whether a serious finding of the review names the place of the mistake. An external
// reviewer gives no findings that a program can read, so it never counts.
func (m Mistake) pointed(e contract.Evidence) bool {
	var list []Finding
	if json.Unmarshal([]byte(e.Findings), &list) != nil {
		return false
	}
	return slices.ContainsFunc(list, func(f Finding) bool {
		return f.Severity != "minor" && m.near(f.File, f.Line)
	})
}

// near reports whether a finding at this line of file is about the place of the mistake.
func (m Mistake) near(file string, line int) bool {
	full, short := names(file)
	return (full == m.File || short == m.File) && line >= m.Line-near && line <= m.To+near
}

// How the built-in review writes its findings into the log, one in each line, and counts them in the summary.
var (
	findingLine  = regexp.MustCompile(`^(?:unverified )?\S+ (.*?):(\d+):(?: |$)`)
	findingCount = regexp.MustCompile(`, (\d+) findings\b`)
)

// objected reports whether an earlier review had a finding of any severity at the place of the mistake.
// known is false when nothing was near, and the log does not hold all that a reviewer found.
func (m Mistake) objected(reviews []contract.Evidence) (before, known bool) {
	known = len(reviews) > 0
	for _, e := range reviews {
		n := 0
		for l := range strings.SplitSeq(e.Log, "\n") {
			f := findingLine.FindStringSubmatch(l)
			if f == nil {
				continue
			}
			n++
			if line, err := strconv.Atoi(f[2]); err == nil && m.near(f[1], line) {
				return true, true
			}
		}
		count := findingCount.FindStringSubmatch(e.Summary)
		known = known && count != nil && count[1] == strconv.Itoa(n)
	}
	return false, known
}

// writer is the model that a job with this plan has, because the reviewer has to be another one.
func (d drill) writer(p contract.Plan) (ports.Worker, error) {
	role, err := d.env.Config.ProfileRole(p.Profile)
	if err != nil { // the settings do not have the profile any more
		role = ""
	}
	w, err := d.models.Worker(cmp.Or(role, "writer"))
	if strings.HasPrefix(d.env.Route.Engine, "exec:") {
		w.Model = d.env.Route.Engine
	}
	return w, err
}

// site is a place for a mistake, with the whole file as it is after it.
type site struct {
	Mistake
	text []byte
}

// choose takes a kind first, or the most frequent one would win nearly every time.
func (d drill) choose(sites []site) site {
	var kinds []string
	for _, s := range sites {
		if !slices.Contains(kinds, s.Kind) {
			kinds = append(kinds, s.Kind)
		}
	}
	kind := kinds[d.pick(len(kinds))]
	sites = slices.DeleteFunc(slices.Clone(sites), func(s site) bool { return s.Kind != kind })
	return sites[d.pick(len(sites))]
}

// plant stages the mistake on top of the change.
func (c *change) plant(ctx context.Context, s site) error {
	id, err := git(ctx, c.clone, nil, s.text, "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	return c.stage(ctx, s.File, strings.TrimSpace(string(id)))
}

// restore takes the mistake out of a file again.
func (c *change) restore(ctx context.Context, file string) error {
	return c.stage(ctx, file, blobOf(c.now[file]))
}

// blobOf returns the id of the content in a line of the index.
func blobOf(line string) string {
	id, _, _ := strings.Cut(line, "\t")
	return id[strings.LastIndex(id, " ")+1:]
}

// stage puts a stored content in the place of a file.
func (c *change) stage(ctx context.Context, file, id string) error {
	mode, _, _ := strings.Cut(c.now[file], " ")
	for _, args := range [][]string{
		{"update-index", "--cacheinfo", mode + "," + id + "," + file},
		{"checkout-index", "--force", "--", file},
	} {
		if _, err := git(ctx, c.clone, nil, nil, args...); err != nil {
			return err
		}
	}
	return nil
}

// sites lists every mistake that can be planted in a changed Go line which is no test.
func (d drill) sites(ctx context.Context, c *change, tmp string) ([]site, error) {
	env := d.env
	env.Settings = env.Config.Feature("tests").Settings
	r, err := newRunner(env, env.Route.Pack)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(tmp, "base-")
	if err != nil {
		return nil, err
	}
	base, err := c.export(ctx, dir, "base", c.base)
	if err != nil {
		return nil, err
	}
	list, err := r.used(c, base)
	if err != nil {
		return nil, err
	}
	tests := testFiles(list) // the tests run with the files of the base there, so nobody would see a mistake
	var out []site
	for _, f := range c.files {
		if !strings.HasPrefix(c.now[f], "100") || !strings.HasSuffix(f, ".go") || fromBase(f, tests) || foreign.MatchString(f) {
			continue
		}
		pkg, err := c.pkg(ctx, path.Dir(f))
		if err != nil {
			return nil, err
		}
		if pkg[f] == nil { // it is not built on this system
			continue
		}
		lines, err := c.added(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, mistakes(f, pkg, lines)...)
	}
	return out, nil
}

var foreign = regexp.MustCompile(`(^|/)(vendor|third_party)/`)

// pkg reads the Go files of a folder that Linux builds, without tests.
func (c *change) pkg(ctx context.Context, dir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for f, line := range c.now {
		if path.Dir(f) != dir || !strings.HasPrefix(line, "100") || !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := git(ctx, c.clone, nil, nil, "cat-file", "blob", blobOf(line))
		if err != nil {
			return nil, err
		}
		on := build.Default
		on.GOOS, on.CgoEnabled = "linux", false
		on.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
		if ok, err := on.MatchFile(dir, path.Base(f)); err == nil && ok {
			out[f] = b
		}
	}
	return out, nil
}

var spanOf = regexp.MustCompile(`(?m)^@@ -\S+ \+(\d+)(?:,(\d+))? @@`)

// added returns the numbers of the lines of a file that the change brought.
func (c *change) added(ctx context.Context, file string) (map[int]bool, error) {
	diff, err := git(ctx, c.clone, nil, nil, "--literal-pathspecs", "diff", "--cached", "--text", "--unified=0", "--no-color", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD", "--", file)
	if err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, m := range spanOf.FindAllSubmatch(diff, -1) {
		at, _ := strconv.Atoi(string(m[1]))
		n := 1
		if len(m[2]) > 0 {
			n, _ = strconv.Atoi(string(m[2]))
		}
		for i := range n {
			out[at+i] = true
		}
	}
	return out, nil
}

// opposite turns a comparison, so that it is wrong for every pair of values.
var opposite = map[token.Token]token.Token{token.EQL: token.NEQ, token.NEQ: token.EQL,
	token.LSS: token.GEQ, token.GEQ: token.LSS, token.GTR: token.LEQ, token.LEQ: token.GTR}

// edit puts text in place of the bytes from a to b.
type edit struct {
	a, b int
	text string
}

func edited(src []byte, edits ...edit) []byte {
	slices.SortFunc(edits, func(x, y edit) int { return y.a - x.a }) // from the end, so that the places stay right
	out := slices.Clone(src)
	for _, e := range edits {
		out = slices.Replace(out, e.a, e.b, []byte(e.text)...)
	}
	return out
}

// mistakes lists what can go wrong in the given lines of a file so that its package, whose files are in
// pkg, still builds. What does not build says nothing about tests or reviewers.
func mistakes(file string, pkg map[string][]byte, lines map[int]bool) []site {
	src := pkg[file]
	fset := token.NewFileSet()
	tree, err := parser.ParseFile(fset, file, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || ast.IsGenerated(tree) {
		return nil
	}
	at := func(p token.Pos) token.Position { return fset.PositionFor(p, false) }
	before := problems(pkg)
	var out []site
	// add takes the first of the ways to make the mistake that builds.
	add := func(kind string, from, to token.Pos, ways ...[]edit) {
		m := Mistake{kind, file, at(from).Line, at(to).Line}
		for l := m.Line; l <= m.To; l++ {
			if !lines[l] {
				return
			}
		}
		for _, w := range ways {
			text := edited(src, w...)
			after := maps.Clone(pkg)
			after[file] = text
			if builds(before, problems(after)) {
				out = append(out, site{m, text})
				return
			}
		}
	}
	// whole gives the full lines of a statement that shares them with no other code.
	whole := func(s ast.Stmt) (edit, bool) {
		a, b := at(s.Pos()).Offset, at(s.End()).Offset
		start := bytes.LastIndexByte(src[:a], '\n') + 1
		end := len(src)
		if i := bytes.IndexByte(src[b:], '\n'); i >= 0 {
			end = b + i + 1
		}
		rest := strings.TrimSpace(string(src[b:end]))
		return edit{start, end, ""}, len(bytes.TrimSpace(src[start:a])) == 0 && (rest == "" || strings.HasPrefix(rest, "//"))
	}
	statements := func(list []ast.Stmt) {
		for i, s := range list {
			full, alone := whole(s)
			if check, ok := s.(*ast.IfStmt); ok {
				if name := failure(check); name != "" && check.Else == nil {
					var before ast.Stmt
					if i > 0 {
						before = list[i-1]
					}
					add(unchecked, s.Pos(), s.End(), forget(src, at, check, before, name, full, alone)...)
				}
				continue
			}
			if alone && at(s.Pos()).Line == at(s.End()).Line && works(s) {
				add(removed, s.Pos(), s.End(), []edit{full})
			}
		}
	}
	for _, d := range tree.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || f.Body == nil {
			continue
		}
		ast.Inspect(f.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if op, ok := opposite[n.Op]; ok {
					a := at(n.OpPos).Offset
					add(turned, n.OpPos, n.OpPos, []edit{{a, a + len(n.Op.String()), op.String()}})
				}
			case *ast.BlockStmt:
				statements(n.List)
			case *ast.CaseClause:
				statements(n.Body)
			case *ast.CommClause:
				statements(n.Body)
			}
			return true
		})
	}
	return out
}

var errName = regexp.MustCompile(`^(err|e|.*(Err|err))[0-9]*$`)

// failure returns the name of the error that an if statement looks at, or "".
func failure(s *ast.IfStmt) string {
	c, ok := s.Cond.(*ast.BinaryExpr)
	if !ok || c.Op != token.NEQ {
		return ""
	}
	x, ok := c.X.(*ast.Ident)
	null, isNil := c.Y.(*ast.Ident)
	if !ok || !isNil || null.Name != "nil" || !errName.MatchString(x.Name) {
		return ""
	}
	return x.Name
}

// forget lists the ways to leave an error check out: without the statement, and with a blank name for
// the error in the statement before, when nobody else reads it.
func forget(src []byte, at func(token.Pos) token.Position, s *ast.IfStmt, before ast.Stmt, name string, full edit, alone bool) [][]edit {
	a, b := at(s.Pos()).Offset, at(s.End()).Offset
	if init, ok := s.Init.(*ast.AssignStmt); ok { // the call stays
		text := func(n ast.Node) string { return string(src[at(n.Pos()).Offset:at(n.End()).Offset]) }
		if init.Tok == token.DEFINE {
			if call, ok := init.Rhs[0].(*ast.CallExpr); ok && len(init.Rhs) == 1 {
				return [][]edit{{{a, b, text(call)}}}
			}
			return nil
		}
		return [][]edit{{{a, b, text(init)}}}
	}
	if s.Init != nil || !alone {
		return nil
	}
	ways := [][]edit{{full}}
	set, ok := before.(*ast.AssignStmt)
	if !ok {
		return ways
	}
	for _, l := range set.Lhs {
		if id, ok := l.(*ast.Ident); ok && id.Name == name {
			blank := edit{at(id.Pos()).Offset, at(id.End()).Offset, "_"}
			ways = append(ways, []edit{full, blank})
			if set.Tok == token.DEFINE { // no new name may be left
				t := at(set.TokPos).Offset
				ways = append(ways, []edit{full, blank, {t, t + len(":="), "="}})
			}
		}
	}
	return ways
}

var logs = regexp.MustCompile(`(?i)^s?log(ger|f)?$`)

// works reports whether a statement does something that a check could miss. A line that only logs does not.
func works(s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.AssignStmt:
		return s.Tok != token.DEFINE
	case *ast.IncDecStmt, *ast.SendStmt, *ast.DeferStmt, *ast.GoStmt, *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		silent := false
		ast.Inspect(s.X, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				silent = silent || logs.MatchString(n.Name)
			case *ast.SelectorExpr:
				x, ok := n.X.(*ast.Ident)
				silent = silent || ok && x.Name == "fmt" && strings.Contains(n.Sel.Name, "rint")
			}
			return !silent
		})
		return !silent
	}
	return false
}

type nothing struct{}

func (nothing) Import(string) (*types.Package, error) { return nil, errors.New("not read") }

// problems counts what the type checker says about a package. The imports are not there, so it always
// says something, and only a difference between two states counts.
func problems(pkg map[string][]byte) map[string]int {
	out := map[string]int{}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range slices.Sorted(maps.Keys(pkg)) {
		f, err := parser.ParseFile(fset, name, pkg[name], parser.SkipObjectResolution)
		if err != nil {
			out["syntax: "+name]++
			continue
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return out
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Implicits: map[ast.Node]types.Object{}}
	conf := types.Config{Importer: nothing{}, Error: func(err error) {
		if e := (types.Error{}); errors.As(err, &e) {
			out[e.Msg]++
		}
	}}
	conf.Check(files[0].Name.Name, fset, files, info) //nolint:errcheck // Error has them all

	// The type checker reports neither an import that it cannot read and nobody uses, nor an unused name
	// whose value comes from one.
	written, local := map[*ast.Ident]bool{}, []*ast.Ident(nil)
	name := func(define bool, list ...ast.Expr) {
		for _, x := range list {
			if id, ok := x.(*ast.Ident); ok && define && id.Name != "_" {
				local = append(local, id)
			} else if ok {
				written[id] = true
			}
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.DEFINE || n.Tok == token.ASSIGN {
					name(n.Tok == token.DEFINE, n.Lhs...)
				}
			case *ast.RangeStmt:
				name(n.Tok == token.DEFINE, n.Key, n.Value)
			case *ast.DeclStmt:
				for _, s := range n.Decl.(*ast.GenDecl).Specs {
					if v, ok := s.(*ast.ValueSpec); ok && n.Decl.(*ast.GenDecl).Tok == token.VAR {
						for _, id := range v.Names {
							name(true, id)
						}
					}
				}
			}
			return true
		})
	}
	used := map[types.Object]bool{}
	for id, o := range info.Uses {
		if !written[id] {
			used[o] = true
		}
	}
	for _, f := range files {
		for _, s := range f.Imports {
			o := info.Implicits[s]
			if s.Name != nil {
				o = info.Defs[s.Name]
			}
			if o != nil && !used[o] && o.Name() != "_" && o.Name() != "." {
				out["unused import: "+s.Path.Value]++
			}
		}
	}
	for _, id := range local {
		if o := info.Defs[id]; o != nil && !used[o] {
			out["unused: "+id.Name]++
		} else if o == nil && info.Uses[id] == nil {
			out["unknown: "+id.Name]++
		}
	}
	return out
}

// builds reports whether a package has no problem that it did not have before. A name that was unknown and
// is gone belongs to an import with another name than its folder, and Go refuses an import without a use.
func builds(before, after map[string]int) bool {
	for p, n := range after {
		if n > before[p] {
			return false
		}
	}
	for p := range before {
		if strings.HasPrefix(p, "undefined: ") && after[p] == 0 {
			return false
		}
	}
	return true
}
