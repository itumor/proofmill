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
	"reflect"
	"regexp"
	"slices"
	"sync"
	"time"
)

// Ledger remembers the last result of each ticket of a route. The orchestrator offers every open
// ticket at every run; the ledger says which of them would only repeat an answer that is known.
type Ledger struct {
	dir string
	mu  sync.Mutex
}

// tries is how often the worker may run for the same ticket and fail. A failure before that, such as
// a forge that does not answer, costs nothing and is tried again without end.
const tries = 3

type entry struct {
	Print  string `json:"print"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	Failed int    `json:"failed"`
	// Plan is the plan that a person was asked about, or that a run had when it was killed. An approval
	// counts for exactly this plan, and a model would write another one the next time, for money.
	Plan json.RawMessage `json:"plan,omitempty"`
	// For is what the plan was made for. It holds less than Print: a label or a limit changes no plan.
	For string `json:"for,omitempty"`
	// Asked is the last answer to the question about the plan, or empty when nobody was asked yet.
	Asked string `json:"asked,omitempty"`
}

// Open uses a folder below data, the private folder of a route.
func Open(data string) (*Ledger, error) {
	dir, err := filepath.Abs(filepath.Join(data, "tickets")) // git works in other folders
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	Sweep(dir)
	return &Ledger{dir: dir}, nil
}

// Print identifies what a result depends on: the ticket with its plan, and the config.
func Print(parts ...any) string {
	h := sha256.New()
	json.NewEncoder(h).Encode(parts)
	return hex.EncodeToString(h.Sum(nil))
}

var odd = regexp.MustCompile(`[^A-Za-z0-9-]`)

// file has a hash in its name, because T-1 and t-1 are one file on some disks.
func (l *Ledger) file(key string) string {
	name := odd.ReplaceAllString(key, "_")
	return filepath.Join(l.dir, name[:min(len(name), 40)]+"-"+Print(key)[:16]+".json")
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
		return e.State, fmt.Sprintf("not tried again until the ticket or the config changes: it failed %d times, the last time with: %s", e.Failed, e.Reason), nil
	case e.State == "refused":
		return e.State, "not tried again, because neither the ticket nor the config changed: " + e.Reason, nil
	case e.State == "opened" || e.State == "exists" || e.State == "planned" || e.State == "checked":
		return e.State, "done before: " + e.State, nil
	}
	return "", "", nil
}

// Save stores a result. worked says that a worker ran, so that another try costs money.
func (l *Ledger) Save(key, print, state, reason string, worked bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	old, err := l.read(key)
	if err != nil {
		return err
	}
	e := entry{Print: print, State: state, Reason: reason}
	if state == "failed" {
		if old.Print == print {
			e.Failed = old.Failed
		}
		if old.Asked != "" || !worked { // a worker that fails may need a better plan, unless a person chose this one
			e.Plan, e.For, e.Asked = old.Plan, old.For, old.Asked
		}
		if worked {
			e.Failed++
		}
	}
	return Replace(l.file(key), e)
}

// Hold stores the plan of a ticket: with an empty asked before a person or the policy is asked about
// it, and with their answer while that is not yes.
func (l *Ledger) Hold(key, print, made, asked string, plan any) error {
	b, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := entry{Print: print, State: "waiting", Reason: asked}
	if asked == "" {
		old, err := l.read(key)
		if err != nil {
			return err
		}
		if old.Print == print { // it failed before, and that still counts
			e.State, e.Reason, e.Failed = old.State, old.Reason, old.Failed
		}
	}
	e.Plan, e.For, e.Asked = b, made, asked
	return Replace(l.file(key), e)
}

// Planned reads the plan that Hold stored into plan. ok says that there is one for the same text, and
// asked is the last answer about it.
func (l *Ledger) Planned(key, print, made string, plan any) (ok bool, asked string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, err := l.read(key)
	if err != nil || len(e.Plan) == 0 {
		return false, "", err
	}
	if e.For == "" { // an earlier release wrote it, and only for a person who was asked
		return e.Print == print, e.Reason, json.Unmarshal(e.Plan, plan)
	}
	if e.For != made {
		return false, "", nil
	}
	return true, e.Asked, json.Unmarshal(e.Plan, plan)
}

// Request is a request that a job opened.
type Request struct {
	Repo, ID string
	Where    string // which repo of which forge, whatever the connection is called

	// An older version did not store these.
	Ticket string   `json:",omitempty"` // the key of the ticket that it is for
	URL    string   `json:",omitempty"`
	Files  []string `json:",omitempty"` // that it changes
}

// requests is one file for all routes. A changed route has a new folder, and its requests stay open.
func (l *Ledger) requests() string {
	return filepath.Join(filepath.Dir(filepath.Dir(l.dir)), "requests.json")
}

func (l *Ledger) opened() (list []Request, err error) {
	b, err := os.ReadFile(l.requests())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list, json.Unmarshal(b, &list)
}

// Requests returns the requests that nobody has seen ended yet. Some may be merged or closed by now.
func (l *Ledger) Requests() ([]Request, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opened()
}

// Opened remembers a request for Open and reports whether it is new. What is known about it already is
// replaced, because a repair may change other files.
func (l *Ledger) Opened(r Request) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list, err := l.opened()
	if err != nil {
		return false, err
	}
	if i := slices.IndexFunc(list, func(q Request) bool { return q.Repo == r.Repo && q.ID == r.ID && q.Where == r.Where }); i >= 0 {
		if reflect.DeepEqual(list[i], r) {
			return false, nil
		}
		list[i] = r
		return false, Replace(l.requests(), list)
	}
	return true, Replace(l.requests(), append(list, r))
}

// Open counts the requests that still wait for a merge, out of those that mine picks. ended asks the
// forge about one of them; an ended one is forgotten, so the list stays short.
func (l *Ledger) Open(mine func(Request) bool, ended func(Request) (bool, error)) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list, err := l.opened()
	if err != nil {
		return 0, err
	}
	n, left := 0, []Request{}
	for _, r := range list {
		if mine(r) {
			gone, err := ended(r)
			if err != nil {
				return 0, err
			}
			if gone {
				continue
			}
			n++
		}
		left = append(left, r)
	}
	if len(left) == len(list) {
		return n, nil
	}
	return n, Replace(l.requests(), left)
}

// Outbox returns the folder that keeps the finished commits of a job until its requests are open.
func (l *Ledger) Outbox(key string) string { return l.file(key) + ".outbox" }

const opened = ".open"

// Deliver takes the finished work out of the outbox. keep leaves a small file with what is known about
// the open requests, without the commits, which are on the forge.
func (l *Ledger) Deliver(key string, keep bool) error {
	file := l.file(key) + opened
	if keep {
		if err := os.Rename(filepath.Join(l.Outbox(key), "job.json"), file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Delivered returns the files that Deliver left.
func (l *Ledger) Delivered() ([]string, error) {
	return filepath.Glob(filepath.Join(l.dir, "*"+opened))
}

const draft = ".new-"

// Sweep removes what a killed process was writing in dir.
func Sweep(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, draft+"*"))
	for _, name := range old { // a young file may belong to a living process
		if i, err := os.Stat(name); err == nil && time.Since(i.ModTime()) > time.Minute {
			os.Remove(name)
		}
	}
}

// Replace writes v as JSON in one step.
func Replace(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), draft)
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
