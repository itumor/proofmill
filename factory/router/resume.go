package router

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/factory/scratch"
)

// The steps that a job goes on from.
const (
	atWriter = "build"  // a killed job: what its writer did is lost
	atChecks = "checks" // a drained job: its last writer has finished, and the file holds what it made
)

// drainLook is how soon a job that waits before a try sees a drain.
var drainLook = time.Second

// saved is what a job leaves on disk while its writer works, for the run after a crash, and what a drained
// job leaves for the next run.
type saved struct {
	Print string `json:"print"` // what the tries were used for
	Step  string `json:"step"`
	Tries *int   `json:"tries"` // a file without a number is broken, and must not count as 0

	// Only after a drain.
	Tests   *testsFor `json:"tests,omitempty"`   // of the tester
	Refused string    `json:"refused,omitempty"` // the plans that did not work, for the planner
	Plans   int       `json:"plans,omitempty"`   // how many they are
	Gone    string    `json:"gone,omitempty"`    // a sum of the last one, which the ledger may still hold

	// Only with atChecks.
	Plan  string    `json:"plan,omitempty"` // a sum of the plan that the writers carried out
	Units []*effort `json:"units,omitempty"`
}

// effort is what the last finished writer of a repo made, and how far the checks of it came.
type effort struct {
	Repo   string              `json:"repo"`
	Base   string              `json:"base"`            // the commit that Patch belongs to
	Head   string              `json:"head,omitempty"`  // the last commit of the request that the work follows; empty before there is one
	Merge  *Conflict           `json:"merge,omitempty"` // that the work solves
	Round  int                 `json:"round,omitempty"`
	Patch  []byte              `json:"patch,omitempty"`
	Lost   bool                `json:"lost,omitempty"`  // Patch may not be stored, or the next writer does not go on from it
	Solve  bool                `json:"solve,omitempty"` // Why is about the files in conflict alone
	Checks []string            `json:"checks,omitempty"`
	Passed bool                `json:"passed,omitempty"` // every check
	Why    string              `json:"why,omitempty"`    // it is refused, so another writer comes next
	Paid   bool                `json:"paid,omitempty"`   // the try of that writer is taken
	By     string              `json:"by,omitempty"`     // what refused the patch before, and how often in a row
	Times  int                 `json:"times,omitempty"`
	Seen   []string            `json:"seen,omitempty"`  // the refused patches before this one, see repeated
	Model  string              `json:"model,omitempty"` // of the writer; empty: git merged it
	Rules  string              `json:"rules,omitempty"` // a sum of what the checks depend on besides the patch and the base
	Proof  []contract.Evidence `json:"evidence,omitempty"`
	Found  string              `json:"findings,omitempty"` // of the evidence that failed

	FailedBefore []results.FailedBefore `json:"failed_before,omitempty"` // of the evidence that was skipped for it

	Evidence []contract.Evidence `json:"-"`
	unit     *unit               // whose clone has Base
	clean    bool                // Patch was looked at for secrets
}

// next names the step that comes after what is saved.
func (s *saved) next() string {
	if slices.ContainsFunc(s.Units, func(w *effort) bool { return w.Why != "" }) {
		return atWriter
	}
	return s.Step
}

// byDrain reports whether a drained job left more than its tries.
func (s *saved) byDrain() bool { return s.Step == atChecks || s.Tests != nil || s.Refused != "" }

func (s *saved) drop(w *effort) {
	s.Units = slices.DeleteFunc(s.Units, func(o *effort) bool { return o == w })
}

func (r *Router) stepFile(key string) string { return filepath.Join(r.ledger.Outbox(key), "step.json") }

// saveStep stores the tries that the job used so far, before a writer starts. Finished work holds its own number,
// see store, and what a drain left of it is older than this writer. A job that goes on after a drain also keeps
// what it got from there, or a kill would lose it now.
func (j *job) saveStep(ctx context.Context) error {
	if j.drained {
		return j.keepWork(ctx)
	}
	if j.box != nil {
		return j.dropStep(j.ticket.Key)
	}
	return j.save(saved{Print: j.print, Step: atWriter, Tries: &j.tries})
}

func (j *job) save(s saved) error {
	if len(s.Units) == 0 {
		s.Step, s.Plan = atWriter, ""
	}
	if s.Tests != nil {
		for _, p := range s.Tests.Probes {
			if patch.FindSecret([]byte(p.Sentence+"\n"+p.File+"\n"+p.Content+"\n"+p.Command), j.known()) != "" {
				s.Tests = nil // the tester writes them again
				break
			}
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	file := j.stepFile(j.ticket.Key)
	bare := s                         // the patches were looked at by scanned, and here they are only letters
	bare.Units, bare.Tests = nil, nil // the tests were looked at above
	for _, w := range s.Units {
		one := *w
		one.Patch = nil
		bare.Units = append(bare.Units, &one)
	}
	text, err := json.Marshal(bare)
	if err != nil {
		return err
	}
	if kind := patch.FindSecret([]byte(string(text)+"\n"+plain(string(text))), j.known()); kind != "" {
		return fmt.Errorf("the step of the job is not saved in %s, because it contains a %s", file, kind)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	if err := ledger.Replace(file, json.RawMessage(raw)); err != nil {
		return fmt.Errorf("cannot save the step of the job in %s: %w", file, err)
	}
	return nil
}

// savedStep reads what a killed or drained run left, or nil. A file that says nothing sure is an error: to
// start over would give the job new tries, and nobody would know.
func (r *Router) savedStep(key string) (*saved, error) {
	file := r.stepFile(key)
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	s := &saved{}
	if err == nil {
		err = json.Unmarshal(raw, s)
	}
	if err == nil && (s.Print == "" || s.Step != atWriter && s.Step != atChecks || s.Tries == nil || *s.Tries < 0) {
		err = errors.New("it does not hold a print, a known step and a number of tries")
	}
	if err == nil && s.Step == atChecks && (s.Plan == "" || len(s.Units) == 0 || slices.ContainsFunc(s.Units, func(w *effort) bool {
		return w == nil || w.Repo == "" || w.Base == "" || w.Lost && w.Why == "" || w.Solve && w.Merge == nil
	})) {
		err = errors.New("it does not say what the writer made")
	}
	if err != nil {
		return nil, fmt.Errorf("the saved step %s of an earlier run cannot be read, so the job does not start: look at the file, and remove it to start over with new tries: %w", file, err)
	}
	return s, nil
}

// endStep removes the saved step of a run that ended by itself. When the run failed or waits, and did not come to
// what a drain left, that work stays for the next one. Work that was taken up does not, or a patch that breaks a
// check each time would block the ticket for ever. The tries of the failed run do not count for the next one, as
// after every failure, so the file keeps its number.
func (j *job) endStep(state string) error {
	if j.left != nil && (state == "failed" || state == "waiting" || j.gated) {
		s := *j.left
		if s.Units = j.untaken(); len(s.Units) > 0 || s.Tests != nil && !j.tested {
			return j.save(s)
		}
	}
	return j.dropStep(j.res.Ticket)
}

// untaken is the work that a drain left and that this run has not taken up yet. It belongs to one plan.
func (j *job) untaken() []*effort {
	if j.left == nil || j.box == nil && len(j.plan.Changes) > 0 && j.left.Plan != ledger.Print(j.plan) {
		return nil
	}
	return j.left.Units
}

// dropStep removes the saved step. One that cannot be read stays for a person.
func (r *Router) dropStep(key string) error {
	if s, err := r.savedStep(key); err != nil || s == nil {
		return nil
	}
	file := r.stepFile(key)
	if err := os.Remove(file); err != nil {
		return err
	}
	os.Remove(filepath.Dir(file)) // only when it is empty, so finished work stays
	return nil
}

// drain is the error of a job that ends before its next step, because the run ends soon.
type drain struct{ error }

func (d drain) Unwrap() error { return d.error }

// ask says, directly before a step of a model, whether it may start.
func (j *job) ask() error {
	if why := j.draining(); why != nil {
		return drain{why}
	}
	j.owed = false
	return nil
}

// draining returns the order of a drain, or nil.
func (j *job) draining() error {
	if j.top == nil || j.top.Drain == nil {
		return nil
	}
	return j.top.Drain()
}

// isDrained reports whether err only says that a drain ended the job: before a step, in a wait, or by its time limit.
func (j *job) isDrained(ctx context.Context, err error) bool {
	return audit.Limit(ctx) == nil && (errors.As(err, new(drain)) || ctx.Err() != nil && j.draining() != nil)
}

func (r *Router) checkName(i int) string {
	if i < len(r.named) {
		return r.named[i]
	}
	return strconv.Itoa(i)
}

func (r *Router) checkNames() (out []string) {
	for i := range r.checks {
		out = append(out, r.checkName(i))
	}
	return out
}

// asksModel reports whether check i may ask a model. The tests run commands. Of the others, such as an
// external program, nobody knows it.
func (r *Router) asksModel(i int) bool { return !strings.HasPrefix(r.checkName(i), "tests ") }

// rules is a sum of what the checks depend on besides the patch and the base. The print of a job has most of it,
// but neither the program nor whether the project is dark, which turns checks on. A job that mends an old request
// keeps the print of that time.
func (j *job) rules() string {
	return ledger.Print(j.program, j.route.WantsDark(), withoutImpact(j.cfg.Features), j.cfg.Models, j.cfg.ExtraProtected, j.route.Pack)
}

// finish takes the patch out of the tree of u and remembers it as the work of the last writer. That writer is
// paid, so this comes to its end also when the time of the job is over.
func (j *job) finish(ctx context.Context, u *unit, model string) (err error) {
	ctx = context.WithoutCancel(ctx)
	if u.patch, err = patch.Diff(ctx, u.clone, u.tree); err != nil {
		return err
	}
	_, err = j.finished(ctx, u, model)
	return err
}

// finished remembers the patch of u as the work of its last writer, which used the model.
func (j *job) finished(ctx context.Context, u *unit, model string) (*effort, error) {
	head, err := patch.Git(context.WithoutCancel(ctx), u.clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	w := &effort{Repo: u.repo, Base: strings.TrimSpace(string(head)), Head: u.pushed, Merge: u.merging, Round: u.round, Patch: u.patch,
		By: u.by, Times: u.times, Seen: slices.Clone(j.seen[u.repo]), Model: model, Rules: j.rules(), unit: u}
	if u.known != nil { // these checks passed before a drain
		w.Checks, w.Evidence = slices.Clone(u.known.Checks), slices.Clone(u.known.Evidence)
	}
	j.latest(w)
	return w, nil
}

// latest makes w the work of the last writer in its repo.
func (j *job) latest(w *effort) {
	if j.did == nil {
		j.did = map[string]*effort{}
	}
	j.did[w.Repo] = w
}

// saveWork is keepWork at the end of a drained job. A try that was taken for a step that did not begin is given back.
func (j *job) saveWork(ctx context.Context) error {
	if j.owed {
		j.tries--
		j.owed = false
		if j.box != nil {
			if err := j.store(j.box); err != nil {
				return err
			}
		}
	}
	return j.keepWork(ctx)
}

// keepWork stores what the finished writers of the job made, so that the next run goes on after them.
func (j *job) keepWork(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	s := saved{Print: j.print, Step: atChecks, Tries: &j.tries, Plan: ledger.Print(j.plan)}
	if j.box == nil { // else it has the tests, and its plan is a good one
		s.Tests, s.Refused, s.Plans, s.Gone = j.wrote, j.refused, j.plans, j.gone
	}
	var bad error
	for _, repo := range slices.Sorted(maps.Keys(j.did)) {
		w := j.did[repo]
		if w.unit != nil && w.unit.joined {
			continue // see preview
		}
		if err := j.pack(ctx, w); err != nil {
			bad = errors.Join(bad, fmt.Errorf("the work of the writer in %s is not saved: %w", repo, err))
		} else if !w.Lost || w.Why != "" { // else nothing is left to go on from
			s.Units = append(s.Units, w)
		}
	}
	for _, w := range j.untaken() { // of repos whose turn did not come
		if j.did[w.Repo] == nil {
			s.Units, s.Plan = append(s.Units, w), j.left.Plan
		}
	}
	if len(s.Units) == 0 {
		if j.box != nil {
			return errors.Join(bad, j.dropStep(j.ticket.Key))
		}
		if !j.saving && s.Tests == nil && s.Refused == "" {
			return bad // the job did nothing yet that costs money
		}
	}
	if err := j.save(s); err != nil {
		bad = errors.Join(bad, err)
		if j.box == nil {
			bad = errors.Join(bad, j.save(saved{Print: j.print, Tries: &j.tries}))
		}
	}
	return bad
}

// during runs one try of a step. When a drain begins meanwhile, it stores at once what the finished writers made,
// because the run may be over before the step is.
func (j *job) during(ctx context.Context, step string, do func() (string, error)) (string, error) {
	if j.top == nil || j.top.Drain == nil || step != "build" && step != "checks" && step != "conflict" {
		return do()
	}
	over, saved := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(saved)
		for {
			select {
			case <-over:
				return
			case <-time.After(drainLook):
			}
			if j.draining() != nil {
				_ = j.keepWork(ctx) // what goes wrong here goes wrong at the end of the job too, which says so
				return
			}
		}
	}()
	defer func() {
		close(over)
		<-saved
	}()
	return do()
}

// pack fills in what the file needs and the job does not. A patch that may hold a secret stays out.
func (j *job) pack(ctx context.Context, w *effort) error {
	w.Proof, w.FailedBefore = w.Evidence, failedBefore(w.Evidence)
	for _, e := range w.Evidence {
		if e.Result == "failed" {
			w.Found = e.Findings
		}
	}
	if w.Lost || w.clean {
		return nil
	}
	ok, err := j.scanned(ctx, w)
	if err != nil {
		return err
	}
	if w.clean = true; !ok {
		w.Patch, w.Lost, w.Solve = nil, true, w.Merge != nil // the clean base has nothing of the request, so a conflict is solved again
	}
	return nil
}

// scanned reports whether the patch of w passes the check for secrets, whatever files it changes. It works in a
// copy of the clone, because a step of the job may use that one right now.
func (j *job) scanned(ctx context.Context, w *effort) (bool, error) {
	if len(w.Patch) == 0 {
		return true, nil
	}
	dir, remove, err := scratch.In(j.tmp, "scan-")
	if err != nil {
		return false, err
	}
	defer remove()
	if err := os.CopyFS(filepath.Join(dir, ".git"), os.DirFS(filepath.Join(w.unit.clone, ".git"))); err != nil {
		return false, err
	}
	u := &unit{clone: dir}
	if err := j.clear(ctx, u, w.Base); err != nil {
		return false, err
	}
	if _, err := patch.Git(ctx, u.clone, nil, w.Patch, "apply", "--index", "--binary", "--whitespace=nowarn", "-"); err != nil {
		return false, err
	}
	files, err := names(ctx, u.clone, "--cached", "HEAD")
	if err != nil {
		return false, err
	}
	if err := j.clear(ctx, u, "HEAD"); err != nil {
		return false, err
	}
	_, err = patch.Apply(ctx, u.clone, w.Patch, files, append(slices.Clone(w.unit.secrets), j.known()...))
	if err != nil && !strings.HasPrefix(err.Error(), "refused: ") {
		return false, err
	}
	return err == nil, nil
}

// leftOf returns what a drain left of the work in a repo that follows the commit head, or nil. merge says
// whether that work solves a conflict. Work of another model does not count: the label of the ticket chooses the
// writer now, and the checks must know who wrote the patch, because no model reviews its own work.
func (j *job) leftOf(repo, head string, merge bool) *effort {
	for _, w := range j.untaken() {
		if w.Repo == repo && w.Head == head && (w.Merge != nil) == merge {
			if writer, err := j.worker(); err == nil && w.Model != "" && writer.Model != w.Model {
				return nil
			}
			return w
		}
	}
	return nil
}

// adopt makes what a drain left the work of the last writer of u.
func (j *job) adopt(u *unit, w *effort) {
	j.left.drop(w)
	w.unit, w.clean, w.Evidence = u, true, w.Proof
	for i := range w.Evidence {
		if w.Evidence[i].Result == "failed" {
			w.Evidence[i].Findings = w.Found
		}
		for _, b := range w.FailedBefore {
			if w.Evidence[i].Name == b.Check && w.Evidence[i].Result == "skipped" {
				w.Evidence[i].BrokenBefore, w.Evidence[i].FailedTests = true, b.Tests
			}
		}
	}
	j.latest(w)
}

// takeUp puts the work that a drain left of u on the base in its clone, so that no writer does it again. It
// does nothing when there is none, or when the base moved and the patch does not fit: then the writer
// begins from the new base, and still hears why the patch was refused. The checks of another base, program or
// setting do not count.
func (j *job) takeUp(ctx context.Context, u *unit) error {
	w := j.leftOf(u.repo, u.pushed, u.merging != nil)
	if w == nil || w.Solve {
		return nil
	}
	head, err := patch.Git(ctx, u.clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	tree := cmp.Or(u.tree, u.clone) // the newest base may be joined into the work already
	if !w.Lost {
		dir, err := os.MkdirTemp(j.tmp, "kept-")
		if err != nil {
			return err
		}
		tree = filepath.Join(dir, "tree")
		if err := os.Mkdir(tree, 0o700); err != nil {
			return err
		}
		env := []string{"GIT_DIR=" + filepath.Join(u.clone, ".git"), "GIT_WORK_TREE=" + tree, "GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
		for _, args := range [][]string{{"read-tree", "HEAD"}, {"checkout-index", "--all", "--force", "--index"}} {
			if _, err := patch.Git(ctx, tree, env, nil, args...); err != nil {
				return err
			}
		}
		if len(w.Patch) > 0 {
			if _, err := patch.Git(ctx, tree, env, w.Patch, "apply", "--index", "--binary", "--whitespace=nowarn", "-"); err != nil {
				if ctx.Err() != nil || !errors.As(err, new(*exec.ExitError)) {
					return err
				}
				if w.Why == "" || w.Merge != nil {
					j.left.drop(w)
					return nil
				}
				w.Patch, w.Lost, tree = nil, true, cmp.Or(u.tree, u.clone)
			}
		}
	}
	j.adopt(u, w) // not before, or a job that is cut off above would lose it
	if (w.Base != strings.TrimSpace(string(head)) || w.Rules != j.rules()) && w.Why == "" {
		w.Checks, w.Evidence, w.Passed = nil, nil, false
	}
	j.seen[u.repo] = w.Seen
	u.tree, u.patch, u.evidence, u.by, u.times, u.back = tree, w.Patch, slices.Clone(w.Evidence), w.By, w.Times, w
	if u.pushed == "" { // else the rounds of the request go on
		u.round = w.Round
	}
	if len(w.Checks) > 0 && w.Why == "" {
		u.known = w
	}
	return nil
}
