package router

import (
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

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

// The records of this step. They belong to no job, and they are all that it remembers.
const (
	baselineMeasured = "baseline.measured"
	baselineMerged   = "baseline.merged"
)

// measured is what the test commands of the packs found on one commit of a main branch.
type measured struct {
	Repo   string   `json:"repo"`
	Where  string   `json:"where"` // as in the ledger, because a repo name can stand for two repos
	Route  []string `json:"packs"` // of the project
	Commit string   `json:"commit"`
	Ran    []string `json:"measured,omitempty"` // the packs that fit the repo and count their tests
	None   []bare   `json:"without_tests,omitempty"`
}

// bare is a pack whose test command ends well and finds no test.
type bare struct {
	Pack  string   `json:"pack"`
	Tests []string `json:"tests"`
	Files []string `json:"files,omitempty"` // patterns of its test files; empty: a new file does not help
}

// names are the patterns of file names, without the folders and without helpers that are no test.
func (b bare) names() []string {
	return slices.DeleteFunc(slices.Clone(b.Files), func(f string) bool { return strings.HasSuffix(f, "/") || !strings.ContainsAny(f, "*?[") })
}

// helps returns the packs for which a new test file would count.
func helps(list []bare) []bare {
	return slices.DeleteFunc(list, func(b bare) bool { return len(b.names()) == 0 })
}

// history is what the audit log says about the tests of one repo.
type history struct {
	last  *measured
	old   bool     // a request was merged before anybody looked, so the project is not new
	ended []string // the packs whose setup request is merged
}

func historyOf(recs []audit.Record, repo, where string, route []string) (h history) {
	for _, r := range recs {
		switch r.Action {
		case baselineMeasured:
			var m measured
			if json.Unmarshal(r.Detail, &m) == nil && m.Where == where && slices.Equal(m.Route, route) {
				h.last = &m
			}
		case baselineMerged:
			var m struct{ Where, Pack string }
			if json.Unmarshal(r.Detail, &m) == nil && m.Where == where {
				h.ended = append(h.ended, m.Pack)
			}
		case "request.state", "autonomy.outcome":
			var m struct {
				Repo, State string
				Merged      bool
			}
			if json.Unmarshal(r.Detail, &m) == nil && m.Repo == repo && (m.Merged || m.State == "merged") {
				h.old = h.old || h.last == nil
			}
		}
	}
	return h
}

// fresh reports whether nobody knows yet what the packs find. A repo that no pack fits, such as an empty one,
// says nothing until it changes.
func (h history) fresh() bool {
	if h.last == nil {
		return !h.old
	}
	return len(h.last.Ran) == 0
}

// open returns the packs that still find no test.
func (h history) open() (out []bare) {
	if h.last == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(h.last.None), func(b bare) bool { return slices.Contains(h.ended, b.Pack) })
}

// baselineKey names the setup job of a pack in a repo, and so its branch. No tracker makes a key with "baseline_"
// in front.
func baselineKey(repo, pack string) string {
	return "baseline_" + strings.TrimPrefix(botKey(repo, strings.Trim(notKey.ReplaceAllString(pack, "-"), "-")), "bot_")
}

func isBaseline(key string) bool { return strings.HasPrefix(key, "baseline_") }

// survey holds what it takes to count the tests of a repo.
type survey struct {
	forge    ports.Forge
	counters []ports.Counter
	in       ports.CheckIn
}

func countersOf(list []ports.Check) (out []ports.Counter) {
	for _, c := range list {
		if n, ok := c.(ports.Counter); ok {
			out = append(out, n)
		}
	}
	return out
}

// concerns reports whether a missing test can keep a request of this project from merging.
func concerns(c *config.Config, r config.Route) bool {
	return len(r.Pack) > 0 && c.Feature("tests").On && c.Feature("request").On && r.Level("code", c.Protected()) != "observe"
}

// head returns the default branch of a repo and its last commit, which is empty in a repo without one.
func (s survey) head(ctx context.Context, repo string) (base, commit string, err error) {
	if base, err = s.forge.Base(ctx, repo); err != nil {
		return "", "", err
	}
	url, env, _ := s.forge.Remote(repo)
	out, err := patch.Git(ctx, os.TempDir(), env, nil, "ls-remote", "--", url, "refs/heads/"+base)
	commit, _, _ = strings.Cut(string(out), "\t")
	return base, strings.TrimSpace(commit), err
}

// measure counts the tests on the main branch.
func (s survey) measure(ctx context.Context, repo, where, base string) (*measured, error) {
	dir, remove, err := scratch.Dir("proofmill-baseline-")
	if err != nil {
		return nil, err
	}
	defer remove()
	url, env, _ := s.forge.Remote(repo)
	in := s.in
	in.Repo, in.Clone = repo, filepath.Join(dir, "clone")
	if _, err := patch.Git(ctx, dir, env, nil, "clone", "--quiet", "--depth", "1", "--no-tags", "--branch", base, "--", url, in.Clone); err != nil {
		return nil, err
	}
	commit, err := patch.Git(ctx, in.Clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	m := &measured{Repo: repo, Where: where, Route: in.Packs, Commit: strings.TrimSpace(string(commit))}
	for _, c := range s.counters {
		list, err := c.Count(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, n := range list {
			if !slices.Contains(m.Ran, n.Pack) {
				m.Ran = append(m.Ran, n.Pack)
			}
			if n.Exit != 0 || n.Passed > 0 { // a command that fails says why by itself
				continue
			}
			i := slices.IndexFunc(m.None, func(b bare) bool { return b.Pack == n.Pack })
			if i < 0 {
				i, m.None = len(m.None), append(m.None, bare{Pack: n.Pack})
			}
			m.None[i].Tests = append(m.None[i].Tests, n.Test)
			for _, f := range n.Files {
				if !slices.Contains(m.None[i].Files, f) {
					m.None[i].Files = append(m.None[i].Files, f)
				}
			}
		}
	}
	return m, nil
}

// Baseline makes the first test of a new project: one request for each pack that finds none in a repo, which a
// person merges. Until then, every other job of the project waits, see unproven. start asks before each job
// whether it may start. When nobody can find out whether there is a test, the jobs go on as if there were one,
// and the next run looks again.
func (r *Router) Baseline(ctx context.Context, start func() (end func(), ok bool)) error {
	r.lack("")
	now := r.newest()
	s := survey{forge: now.forge, counters: countersOf(now.tests), in: ports.CheckIn{Packs: r.route.Pack, Sandbox: now.sandbox, Models: now.models}}
	if r.noBaseline || !concerns(now.cfg, r.route) || len(s.counters) == 0 {
		return nil
	}
	r.busy(1) // the first look runs the tests of every repo
	defer r.busy(-1)
	recs, err := r.log.Records()
	if err != nil {
		return err
	}
	var errs []error
	var work []*setup
	for _, repo := range r.route.To.Repos {
		list, err := r.bare(ctx, s, repo, recs)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
		}
		work = append(work, list...)
	}
	say := func() {
		var why []string
		for _, w := range work {
			why = append(why, w.why())
		}
		r.lack(strings.Join(why, "; "))
	}
	say() // before the first job, which may take its time or not start at all
	for _, w := range work {
		if w.state != "" && !(w.state == "open" && r.begun(w.key)) || !r.mine(w) {
			continue
		}
		end, ok := start()
		if !ok {
			break
		}
		j := r.job(w.key)
		j.Router, j.ticket = j.only(w.repo), w.ticket()
		plan := w.plan()
		j.work(ctx, nil, func(ctx context.Context) (string, error) { return j.run(ctx, &plan) })
		end()
		w.job = j.res.State
		if len(j.res.Requests) > 0 {
			w.state, w.url = "open", j.res.Requests[0]
		}
		say()
	}
	return errors.Join(errs...)
}

func (r *Router) lack(why string) {
	r.mu.Lock()
	r.lacking = why
	r.mu.Unlock()
}

// mine reports whether no other route of this run has the setup job.
func (r *Router) mine(w *setup) bool {
	if r.Seen == nil {
		return true
	}
	who, _ := r.Seen.LoadOrStore("baseline\x00"+r.where(w.repo)+"\x00"+w.pack.Pack, r.data)
	return who == r.data
}

// setup is a pack without a test in one repo.
type setup struct {
	repo  string
	pack  bare
	key   string
	state string // of its request: open or closed; empty: there is none
	url   string
	job   string // how the job ended in this run
}

// bare returns the packs that have no test in repo now, and records what it found out.
func (r *Router) bare(ctx context.Context, s survey, repo string, recs []audit.Record) (out []*setup, err error) {
	where := r.where(repo)
	h := historyOf(recs, repo, where, r.route.Pack)
	if !h.fresh() && len(helps(h.open())) == 0 {
		return nil, nil
	}
	left := func() (out []*setup) {
		for _, b := range helps(h.open()) {
			out = append(out, &setup{repo: repo, pack: b, key: baselineKey(repo, b.Pack)})
		}
		return out
	}
	base, commit, err := s.head(ctx, repo)
	if err != nil || commit == "" {
		return unseen(left()), err
	}
	look := func(list []*setup) (open []*setup, err error) {
		for _, w := range list {
			q, err := r.forge.Find(ctx, repo, base, branchOf(w.key))
			if errors.Is(err, ports.ErrNotFound) {
				open = append(open, w)
				continue
			} else if err != nil {
				return unseen(list), err
			}
			st, err := r.forge.State(ctx, repo, q.ID)
			if st.State == "" { // else only the CI cannot be read, which does not matter here
				return unseen(list), cmp.Or(err, errors.New("the forge does not say how the setup request is"))
			}
			if w.state, w.url = st.State, q.URL; w.state != "merged" {
				open = append(open, w)
				continue
			}
			if err := r.record(baselineMerged, "", map[string]string{"repo": repo, "where": where, "pack": w.pack.Pack, "url": q.URL}); err != nil {
				return unseen(list), err
			}
			h.ended = append(h.ended, w.pack.Pack)
		}
		return open, nil
	}
	if out, err = look(left()); err != nil {
		return out, err
	}
	if (len(out) == 0 && !h.fresh()) || h.last != nil && h.last.Commit == commit {
		return out, nil
	}
	w, err := r.models.Worker("writer")
	if err != nil {
		return out, err
	}
	s.in.Image = w.Image
	m, err := s.measure(ctx, repo, where, base)
	if err != nil {
		return out, err
	}
	if err := r.record(baselineMeasured, "", m); err != nil {
		return out, err
	}
	h.last = m
	return look(left())
}

// unseen marks setup jobs whose request nobody could look for, so that no second one is made.
func unseen(list []*setup) []*setup {
	for _, w := range list {
		w.state = "unknown"
	}
	return list
}

const wayOut = "add a test to the main branch, or set baseline_test: false for this project"

// why is the reason of every job that waits for w. It stays the same as long as nothing happens.
func (w *setup) why() string {
	text := fmt.Sprintf("the pack %s finds no test on the main branch of %s, so this job waits until ", w.pack.Pack, w.repo)
	switch {
	case w.state == "closed":
		return text + fmt.Sprintf("there is one. The setup request %s was closed without a merge, and the factory opens no other one: %s", w.url, wayOut)
	case w.state == "open":
		return text + fmt.Sprintf("a person merges the setup request %s", w.url)
	case w.job != "":
		return text + fmt.Sprintf("there is one. The setup job %s ended as %s, without a request: read its reason in the log, %s", w.key, w.job, wayOut)
	}
	return text + "the setup request with a first test is merged"
}

// unproven lets a job wait as long as its project has no test. An empty state means that it may start. The ledger
// must not keep the answer, so every run asks again.
func (j *job) unproven() (string, error) {
	j.top.mu.Lock()
	why := j.top.lacking
	j.top.mu.Unlock()
	if why == "" || isBaseline(j.ticket.Key) {
		return "", nil
	}
	last, begun, err := j.answered()
	if err != nil {
		return "failed", err
	}
	j.open, j.named = true, true
	j.settled = !begun && last == "waiting "+why // nothing is new
	return "waiting", errors.New(why)
}

const baselineGuide = "https://github.com/itumor/proofmill/blob/main/docs/factory/govern/README.md#the-first-test-of-a-new-project"

// ticket is the task of the setup job. It depends on nothing that changes with time, or the job would be another one.
func (w *setup) ticket() contract.Ticket {
	return contract.Ticket{Key: w.key, Title: "Add a first test for the pack " + w.pack.Pack, Author: proofmill.Name, URL: baselineGuide,
		Body: fmt.Sprintf(`The repo %[1]s has no test that the pack %[2]s finds, so the check %[3]s is skipped for every change.

Add one small test in the usual style of this kind of repo. Usually one new file with one test is enough.

- Only add new test files. Change no file that is there, and add no dependency.
- The name of the file has to match one of these patterns: %[4]s
- The test checks something real about the repo: call a function inside the test and compare its result with the right one. Choose one whose result depends on its input. When the repo has no code yet, read a file that is there, such as the one that names the project, and compare what it says.
- The test must be able to fail. The factory breaks the rest of the repo on purpose: it turns comparisons around, lets other functions panic, and writes nonsense into files that are no code. A test that still passes then is refused.
- The test needs no network, no clock and no secret.
`, w.repo, w.pack.Pack, strings.Join(w.pack.Tests, " and "), strings.Join(w.pack.names(), ", "))}
}

// deepest is how many folders a new test file can be in.
const deepest = 4

// scope writes patterns of a pack, which count in every folder, as patterns of a plan, which count from the root.
func (w *setup) scope() (out []string) {
	for _, f := range w.pack.Files {
		if folder, ok := strings.CutSuffix(f, "/"); ok {
			if slices.Contains(packs.UsualTests, f) { // others hold more than tests
				out = append(out, f, "*/"+folder+"/*")
			}
			continue
		}
		f = strings.TrimPrefix(f, "/")
		for n := range deepest + 1 {
			if n > 0 && strings.Contains(f, "/") {
				break
			}
			out = append(out, strings.Repeat("*/", n)+f)
		}
	}
	return out
}

func (w *setup) plan() contract.Plan {
	var names []string
	for _, f := range w.pack.names() {
		names = append(names, "-name '"+strings.ReplaceAll(path.Base(f), "'", `'\''`)+"'")
	}
	return contract.Plan{
		Scope:     fmt.Sprintf("Add one small test to %s that the pack %s finds. Only new test files, nothing else.", w.repo, w.pack.Pack),
		RiskClass: "code",
		Changes:   []contract.Change{{Repo: w.repo, Files: w.scope()}},
		AcceptanceChecks: []contract.Check{{Name: "the repo has a test file",
			Command: `find . \( -name .proofmill-run -o -name node_modules -o -name vendor \) -prune -o -type f \( ` + strings.Join(names, " -o ") + ` \) -print | grep .`}},
		ExpectedResult: fmt.Sprintf("The check %s finds a test that passes, and that fails when the code is wrong.", strings.Join(w.pack.Tests, " and ")),
	}
}

// Untested says for a new project which pack finds no test on the main branch of which repo, and what that means.
// It writes nothing. Offline it only knows what the log says.
func Untested(ctx context.Context, env ports.Env, recs []audit.Record, offline bool) (out []string) {
	if !concerns(env.Config, env.Route) {
		return nil
	}
	list, err := packs.Load(env.Config.Dir, env.Route.Pack)
	if err != nil {
		return nil // which is a problem of its own
	}
	var counting []string
	for _, p := range list {
		if slices.ContainsFunc(p.Tests, func(t packs.Test) bool { return t.Passed != "" }) {
			counting = append(counting, p.Name)
		}
	}
	checks, err := ports.Get[ports.Check](env, "tests")
	if len(counting) == 0 || err == nil && len(countersOf(checks)) == 0 {
		return nil
	}
	var s survey
	ready := err
	if ready == nil {
		s, ready = surveyOf(env, checks)
	}
	for _, repo := range env.Route.To.Repos {
		where := ""
		if s.forge != nil {
			where = (&Router{forge: s.forge}).where(repo)
		}
		h := historyOf(recs, repo, where, env.Route.Pack)
		if !h.fresh() && len(h.open()) == 0 {
			continue
		}
		known := !h.fresh()
		if ready == nil && !offline {
			if base, commit, err := s.head(ctx, repo); err == nil && commit != "" && !(known && h.last.Commit == commit) {
				if m, err := s.measure(ctx, repo, where, base); err == nil {
					h.last, known = m, true
				}
			}
		}
		if !known {
			out = append(out, fmt.Sprintf("it is not known yet whether a test is on the main branch of %s for: %s. Without one, no request there merges by itself.", repo, strings.Join(counting, ", ")))
		}
		for _, b := range h.open() {
			line := fmt.Sprintf("the pack %s finds no test on the main branch of %s, so no request there merges by itself until one is there.", b.Pack, repo)
			switch {
			case len(b.names()) == 0:
				line += " A new test file does not change that, so the factory makes no setup request."
			case env.Route.Baseline():
				line += " The factory opens one small setup request with a first test, which a person merges, and the other tickets of the project wait for it."
			default:
				line += " The setup request is off with baseline_test: false, so add a test yourself."
			}
			out = append(out, line)
		}
	}
	return out
}

func surveyOf(env ports.Env, checks []ports.Check) (s survey, err error) {
	if s.forge, err = Forge(env); err != nil {
		return s, err
	}
	s.counters, s.in.Packs = countersOf(checks), env.Route.Pack
	if s.in.Sandbox, err = need[ports.Sandbox](env, "sandbox"); err != nil {
		return s, err
	}
	if s.in.Models, err = need[ports.Models](env, "model_choice"); err != nil {
		return s, err
	}
	w, err := s.in.Models.Worker("writer")
	s.in.Image = w.Image
	return s, err
}
