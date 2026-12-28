// Package ledger remembers what happened to a ticket: its last result, and finished commits whose
// request is not open yet.
package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// Ledger remembers the last result of each ticket of a route. The orchestrator offers every open
// ticket at every run; the ledger says which of them would only repeat an answer that is known.
type Ledger struct {
	dir string
	mu  sync.Mutex
}

// tries is how often a ticket may fail for a reason that is not in the ticket, such as a forge
// that does not answer.
const tries = 3

type entry struct {
	Print  string `json:"print"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	Failed int    `json:"failed"`
}

// Open uses a folder below data, the private folder of a route.
func Open(data string) (*Ledger, error) {
	dir, err := filepath.Abs(filepath.Join(data, "tickets")) // git works in other folders
	if err != nil {
		return nil, err
	}
	return &Ledger{dir: dir}, os.MkdirAll(dir, 0o700)
}

// Print identifies what a result depends on: the ticket with its plan, and the config.
func Print(parts ...any) string {
	h := sha256.New()
	json.NewEncoder(h).Encode(parts)
	return hex.EncodeToString(h.Sum(nil))
}

var plainKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (l *Ledger) file(key string) string {
	if !plainKey.MatchString(key) {
		key = "x-" + Print(key)
	}
	return filepath.Join(l.dir, key+".json")
}

func (l *Ledger) read(key string) (e entry, err error) {
	b, err := os.ReadFile(l.file(key))
	if errors.Is(err, fs.ErrNotExist) {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	return e, json.Unmarshal(b, &e)
}

// Settled returns the last state of a ticket and why it need not run again, or two empty strings.
func (l *Ledger) Settled(key, print string) (state, why string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, err := l.read(key)
	switch {
	case err != nil || e.Print != print:
		return "", "", err
	case e.State == "failed" && e.Failed >= tries:
		return e.State, fmt.Sprintf("not tried again: it failed %d times, the last time with: %s", e.Failed, e.Reason), nil
	case e.State == "refused":
		return e.State, "not tried again, because neither the ticket nor the config changed: " + e.Reason, nil
	case e.State == "opened" || e.State == "exists" || e.State == "planned" || e.State == "checked":
		return e.State, "done before: " + e.State, nil
	}
	return "", "", nil
}

// Save stores a result.
func (l *Ledger) Save(key, print, state, reason string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	old, err := l.read(key)
	if err != nil {
		return err
	}
	e := entry{Print: print, State: state, Reason: reason}
	if state == "failed" {
		if e.Failed = 1; old.Print == print {
			e.Failed = old.Failed + 1
		}
	}
	return Replace(l.file(key), e)
}

// Outbox returns the folder that keeps the finished commits of a job until its requests are open.
func (l *Ledger) Outbox(key string) string { return l.file(key) + ".outbox" }

// Replace writes v as JSON in one step.
func Replace(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
