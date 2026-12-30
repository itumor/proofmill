package router

import (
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
	"github.com/itumor/proofmill/factory/scheduler/ledger"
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

	Tests *testsFor `json:"tests,omitempty"` // of the tester, only after a drain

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
	Proof  []contract.Evidence `json:"evidence,omitempty"`
	Found  string              `json:"findings,omitempty"` // of the evidence that failed

	Evidence []contract.Evidence `json:"-"`
	unit     *unit               // whose clone has Base as its HEAD
	tree     string              // the files
}

// next names the step that comes after what is saved.
func (s *saved) next() string {
	if slices.ContainsFunc(s.Units, func(w *effort) bool { return w.Why != "" }) {
		return atWriter
	}
	return s.Step
}

func (s *saved) drop(w *effort) {
	s.Units = slices.DeleteFunc(s.Units, func(o *effort) bool { return o == w })
}

func (r *Router) stepFile(key string) string { return filepath.Join(r.ledger.Outbox(key), "step.json") }

// saveStep stores the tries that the job used so far. Finished work holds its own number, see store.
func (j *job) saveStep() error {
	return j.save(saved{Print: j.print, Step: atWriter, Tries: &j.tries})
}

func (j *job) save(s saved) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	file := j.stepFile(j.ticket.Key)
	bare := s                         // the patches were looked at by scanned, and here they are only letters
	bare.Units, bare.Tests = nil, nil // finished work keeps the tests in the same folder, see box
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

// dropStep removes the saved step of a run that ended by itself. One that cannot be read stays for a person.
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

// finished remembers the files of u as the work of its last writer.
func (j *job) finished(u *unit) *effort {
	if j.did == nil {
		j.did = map[string]*effort{}
	}
	w := &effort{Repo: u.repo, Head: u.pushed, Merge: u.merging, Round: u.round, unit: u, tree: u.tree}
	j.did[u.repo] = w
	return w
}

// saveWork stores what the finished writers of a drained job made, so that the next run goes on after them.
// A try that was taken for a step that did not begin is given back.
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
	s := saved{Print: j.print, Step: atChecks, Tries: &j.tries, Plan: ledger.Print(j.plan)}
	if j.box == nil { // else it has them
		s.Tests = j.wrote
	}
	if len(j.did) == 0 && (j.box != nil || !j.saving && (s.Tests == nil || j.left != nil && j.left.Tests == s.Tests)) {
		return nil // the job did not come further than the file, if there is one
	}
	var bad error
	for _, repo := range slices.Sorted(maps.Keys(j.did)) {
		w := j.did[repo]
		if err := j.pack(ctx, w); err != nil {
			bad = errors.Join(bad, fmt.Errorf("the work of the writer in %s is not saved: %w", repo, err))
		} else if !w.Lost || w.Why != "" { // else nothing is left to go on from
			s.Units = append(s.Units, w)
		}
	}
	if j.left != nil && j.left.Plan == s.Plan { // of repos whose turn did not come
		for _, w := range j.left.Units {
			if j.did[w.Repo] == nil {
				s.Units = append(s.Units, w)
			}
		}
	}
	if len(s.Units) == 0 {
		if j.box != nil {
			return bad
		}
		s.Step, s.Plan = atWriter, ""
	}
	if err := j.save(s); err != nil {
		bad = errors.Join(bad, err)
		if j.box == nil {
			bad = errors.Join(bad, j.saveStep())
		}
	}
	return bad
}

// pack fills in what the file needs and the job does not. A patch that may hold a secret stays out.
func (j *job) pack(ctx context.Context, w *effort) error {
	head, err := patch.Git(ctx, w.unit.clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	w.Base, w.Proof = strings.TrimSpace(string(head)), w.Evidence
	for _, e := range w.Evidence {
		if e.Result == "failed" {
			w.Found = e.Findings
		}
	}
	if w.Lost {
		return nil
	}
	// The next writer may have been about to get these files, without the scenarios.
	if err := w.unit.reveal(ctx, w.tree); err != nil {
		return err
	}
	if w.Patch, err = patch.Diff(ctx, w.unit.clone, w.tree); err != nil {
		return err
	}
	ok, err := j.scanned(ctx, w.unit, w.Patch)
	if !ok {
		w.Patch, w.Lost, w.Solve = nil, true, w.Merge != nil // the clean base has nothing of the request, so a conflict is solved again
	}
	return err
}

// scanned reports whether a patch passes the check for secrets, whatever files it changes. It uses up the
// clone, so it is for a job that ends.
func (j *job) scanned(ctx context.Context, u *unit, p []byte) (bool, error) {
	if len(p) == 0 {
		return true, nil
	}
	if err := j.clear(ctx, u, "HEAD"); err != nil {
		return false, err
	}
	if _, err := patch.Git(ctx, u.clone, nil, p, "apply", "--index", "--binary", "--whitespace=nowarn", "-"); err != nil {
		return false, err
	}
	files, err := names(ctx, u.clone, "--cached", "HEAD")
	if err != nil {
		return false, err
	}
	if err := j.clear(ctx, u, "HEAD"); err != nil {
		return false, err
	}
	_, err = patch.Apply(ctx, u.clone, p, files, append(slices.Clone(u.secrets), j.known()...))
	if err != nil && !strings.HasPrefix(err.Error(), "refused: ") {
		return false, err
	}
	return err == nil, nil
}

// leftOf returns what a drain left of the work in a repo that follows the commit head, or nil. merge says
// whether that work solves a conflict.
func (j *job) leftOf(repo, head string, merge bool) *effort {
	if j.left == nil || j.box == nil && j.left.Plan != ledger.Print(j.plan) {
		return nil
	}
	for _, w := range j.left.Units {
		if w.Repo == repo && w.Head == head && (w.Merge != nil) == merge {
			return w
		}
	}
	return nil
}

// takeUp puts the work that a drain left of u on the base in its clone, so that no writer does it again. It
// does nothing when there is none, or when the base moved and the patch does not fit: then the writer
// begins from the new base, and still hears why the patch was refused. The checks of another base do not count.
func (j *job) takeUp(ctx context.Context, u *unit) error {
	w := j.leftOf(u.repo, u.pushed, u.merging != nil)
	if w == nil || w.Solve {
		return nil
	}
	head, err := patch.Git(ctx, u.clone, nil, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	tree := u.clone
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
				w.Patch, w.Lost, tree = nil, true, u.clone
			}
		}
	}
	j.left.drop(w) // not before, or a job that is cut off above would lose it
	w.Evidence = w.Proof
	for i := range w.Evidence {
		if w.Evidence[i].Result == "failed" {
			w.Evidence[i].Findings = w.Found
		}
	}
	if w.Base != strings.TrimSpace(string(head)) && w.Why == "" {
		w.Checks, w.Evidence, w.Passed = nil, nil, false
	}
	w.unit, w.tree = u, tree
	u.tree, u.patch, u.evidence, u.by, u.times, u.back = tree, w.Patch, slices.Clone(w.Evidence), w.By, w.Times, w
	if u.pushed == "" { // else the number names a branch, see keep
		u.round = w.Round
	}
	if len(w.Checks) > 0 && w.Why == "" {
		u.known = w
	}
	if j.did == nil {
		j.did = map[string]*effort{}
	}
	j.did[u.repo] = w
	return nil
}
