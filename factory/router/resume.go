package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
)

// atWriter is the step that a killed job goes on from. Nothing that comes after the writer is kept
// before the work is finished, so it is the only one.
const atWriter = "build"

// saved is what a job leaves on disk while its writer works, for the run after a crash.
type saved struct {
	Print string `json:"print"` // what the tries were used for
	Step  string `json:"step"`
	Tries *int   `json:"tries"` // a file without a number is broken, and must not count as 0
}

func (r *Router) stepFile(key string) string { return filepath.Join(r.ledger.Outbox(key), "step.json") }

// saveStep stores the tries that the job used so far. Finished work holds its own number, see store.
func (j *job) saveStep() error {
	raw, err := json.Marshal(saved{Print: j.print, Step: atWriter, Tries: &j.tries})
	if err != nil {
		return err
	}
	file := j.stepFile(j.ticket.Key)
	if kind := patch.FindSecret(raw, j.known()); kind != "" {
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

// savedStep reads what a killed run left, or nil. A file that says nothing sure is an error: to start
// over would give the job new tries, and nobody would know.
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
	if err == nil && (s.Print == "" || s.Step != atWriter || s.Tries == nil || *s.Tries < 0) {
		err = errors.New("it does not hold a print, a known step and a number of tries")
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
