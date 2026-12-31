// Package control holds what is true of a data folder beyond one process: whether somebody stopped the
// factory, which process keeps it running, and whether that one should end soon.
package control

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

// Order is the order of a person to stop. It holds until somebody starts the factory again.
type Order struct {
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	Now bool      `json:"now,omitempty"` // end the running jobs too
}

func (o *Order) Error() string {
	at := ""
	if !o.At.IsZero() {
		at = " at " + o.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	return fmt.Sprintf("the factory was stopped by %s%s, and works again after a start", cmp.Or(o.By, "somebody"), at)
}

func orderFile(data string) string { return filepath.Join(data, "stopped.json") }

// Stopped returns the order to stop, or nil. An order that cannot be read is still an order.
func Stopped(data string) *Order {
	b, err := os.ReadFile(orderFile(data))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	o := &Order{}
	if err != nil || json.Unmarshal(b, o) != nil {
		return &Order{}
	}
	return o
}

// Check is Stopped as an error, for the line before a start or a merge.
func Check(data string) error {
	if o := Stopped(data); o != nil {
		return o
	}
	return nil
}

// Stop stores the order. A second one can only make the first one stricter.
func Stop(data, by string, now bool) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	o := Order{By: by, At: time.Now().UTC(), Now: now}
	if was := Stopped(data); was != nil && !was.At.IsZero() {
		o.By, o.At, o.Now = was.By, was.At, was.Now || now
	}
	err := replace(orderFile(data), o)
	if err == nil {
		return nil
	}
	// A full disk still takes an empty file, and that is an order too, see Stopped.
	f, bad := os.OpenFile(orderFile(data), os.O_CREATE|os.O_WRONLY, 0o600)
	if bad != nil {
		return err
	}
	f.Close()
	if s := Stopped(data); now && (s == nil || !s.Now) {
		return fmt.Errorf("no new job starts, but the running jobs go on to their end: %w", err)
	}
	return nil
}

// Start takes the order back.
func Start(data string) error {
	if err := os.Remove(orderFile(data)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Watch is what the process that keeps the factory running says about itself.
type Watch struct {
	PID      int       `json:"pid"`
	By       string    `json:"by"`
	Since    time.Time `json:"since"`
	Working  bool      `json:"working"` // a round is under way
	Next     time.Time `json:"next,omitzero"`
	Failures int       `json:"failures,omitempty"` // rounds that failed one after the other
	Problem  string    `json:"problem,omitempty"`  // of the last round
	// Places says who has the places while the projects work side by side.
	Places *Places   `json:"places,omitempty"`
	Sign   time.Time `json:"sign,omitzero"` // the last sign of life, see Alive; Watching leaves it out
}

// Places is who has the places of limits.parallel, and who waits for one.
type Places struct {
	Taken []Taken  `json:"taken,omitempty"`
	Waits []Queued `json:"waits,omitempty"` // the tickets that would start if there were a place
}

// Taken is how many places one project has.
type Taken struct {
	Project string `json:"project"`
	Jobs    int    `json:"jobs"`
}

// Queued is a ticket that waits for a place.
type Queued struct {
	Ticket  string `json:"ticket"` // as the tracker calls it
	Project string `json:"project"`
	Why     string `json:"why,omitempty"` // when it is not that all places are taken
}

// Who says in words which projects have the places.
func (p *Places) Who() string {
	var out []string
	for _, t := range p.Taken {
		out = append(out, fmt.Sprintf("%s has %d", t.Project, t.Jobs))
	}
	if len(out) == 0 {
		return "no project has one"
	}
	return strings.Join(out, ", ")
}

// Text says in words for what the ticket waits.
func (q Queued) Text() string {
	text := fmt.Sprintf("%s of %s waits for a place", q.Ticket, q.Project)
	if q.Why != "" {
		text += ": " + q.Why
	}
	return text
}

// Keeper is held by the one process that keeps the factory running.
type Keeper struct {
	data string
	lock *os.File
	mu   sync.Mutex
	w    Watch
}

func watchFile(data string) string { return filepath.Join(data, "watch.json") }

// ErrKept says that another process keeps this factory running.
var ErrKept = errors.New("another process keeps this factory running already")

// hold takes the lock of the keeper. The kernel frees it when the process ends, however it ends.
func hold(data string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(data, "watch.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, ErrKept
	}
	return f, nil
}

// Keep makes this process the keeper.
func Keep(data, by string) (*Keeper, error) {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, err
	}
	var f *os.File
	var err error
	for range 20 { // a panel that looks has the lock for a moment
		if f, err = hold(data); !errors.Is(err, ErrKept) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	if err := os.Remove(drainFile(data)); err != nil && !errors.Is(err, fs.ErrNotExist) { // it was for an earlier keeper
		f.Close()
		return nil, err
	}
	k := &Keeper{data: data, lock: f, w: Watch{PID: os.Getpid(), By: by, Since: time.Now().UTC()}}
	if err := k.Say(func(*Watch) {}); err != nil {
		f.Close()
		return nil, err
	}
	return k, nil
}

// Say changes what the keeper says about itself.
func (k *Keeper) Say(change func(w *Watch)) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	change(&k.w)
	return replace(watchFile(k.data), k.w)
}

// Close ends the keeping. After a drain a last sign of life stays, as after a single run: a person wanted this
// end, and the next run has some time to begin. When none does, the factory counts as dead.
func (k *Keeper) Close() error {
	if Draining(k.data) != nil {
		return errors.Join(Sign(k.data), k.lock.Close())
	}
	return errors.Join(os.Remove(watchFile(k.data)), k.lock.Close())
}

// Watching returns what the keeper says, or nil when no process keeps the factory running. The sign of life is
// not in it: the panel loads a page again when this changes.
func Watching(data string) *Watch {
	if _, err := os.Stat(watchFile(data)); err != nil {
		return nil
	}
	if f, err := hold(data); err == nil { // nobody has it, so the file is from a process that was killed
		f.Close()
		return nil
	} else if !errors.Is(err, ErrKept) {
		return nil
	}
	w := &Watch{}
	if b, err := os.ReadFile(watchFile(data)); err != nil || json.Unmarshal(b, w) != nil {
		return nil
	}
	if w.PID == 0 { // the sign of a single run, while another look holds the lock for a moment
		return nil
	}
	w.Sign = time.Time{}
	return w
}

// replace writes v as a whole or not at all, also when the machine stops in the middle.
func replace(file string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+"-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), file)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Halt stops the factory for who. The order comes before the record, because a log that cannot be
// written must not keep the factory at work.
func Halt(log *audit.Log, data, who string, now bool) error {
	if err := Stop(data, who, now); err != nil {
		return err
	}
	if _, err := log.Append(who, "factory.stopped", "", map[string]bool{"now": now}); err != nil {
		return fmt.Errorf("the factory is stopped, but the log does not say so: %w", err)
	}
	return nil
}

// Release lets the factory work again for who. A start that is not in the log does not count.
func Release(log *audit.Log, data, who string) error {
	if Stopped(data) == nil {
		return nil
	}
	if _, err := log.Append(who, "factory.started", "", nil); err != nil {
		return err
	}
	return Start(data)
}

// Drain is the order of a person that the run of now ends soon: no job starts another step of a model, and
// the run ends when the last one has ended its step. It is no stop: it counts for one keeper only, and the
// next one works without a start.
type Drain struct {
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Until time.Time `json:"until"` // then the run ends in any case
	PID   int       `json:"pid"`   // of the keeper that it is for
	Since time.Time `json:"since"`
}

func (d *Drain) Error() string {
	return fmt.Sprintf("the run ends soon, because %s asked for it at %s, and the next run goes on with this job",
		cmp.Or(d.By, "somebody"), d.At.UTC().Format("2006-01-02 15:04 UTC"))
}

// ErrNoKeeper says that there is no run to drain.
var ErrNoKeeper = errors.New("no run --watch works with this data folder, so there is nothing to drain")

func drainFile(data string) string { return filepath.Join(data, "drain.json") }

func readDrain(data string) *Drain {
	d := &Drain{}
	if b, err := os.ReadFile(drainFile(data)); err != nil || json.Unmarshal(b, d) != nil {
		return nil
	}
	return d
}

// Draining returns the order to drain the keeper of now, or nil. One for an earlier keeper is none.
func Draining(data string) *Drain {
	d := readDrain(data)
	if d == nil {
		return nil
	}
	w := &Watch{}
	if b, err := os.ReadFile(watchFile(data)); err != nil || json.Unmarshal(b, w) != nil || w.PID != d.PID || !w.Since.Equal(d.Since) {
		return nil
	}
	return d
}

// Drained reports whether somebody drained the last keeper, and none came after it.
func Drained(data string) bool {
	return Watching(data) == nil && readDrain(data) != nil // the next keeper removes the order
}

// DrainKeeper drains the keeper of now for who, and ends it after limit at the latest. A second order can only make
// the time shorter. One that is not in the log does not count.
func DrainKeeper(log *audit.Log, data, who string, limit time.Duration) (*Drain, error) {
	if limit <= 0 {
		return nil, errors.New("the time limit of a drain must be positive")
	}
	w := Watching(data)
	if w == nil {
		return nil, ErrNoKeeper
	}
	now := time.Now().UTC()
	d := &Drain{By: who, At: now, Until: now.Add(limit), PID: w.PID, Since: w.Since}
	if was := Draining(data); was != nil {
		if was.Until.Before(d.Until) {
			d.Until = was.Until
		}
		d.By, d.At = was.By, was.At
	}
	if _, err := log.Append(who, "factory.draining", "", map[string]any{"until": d.Until, "pid": d.PID}); err != nil {
		return nil, err
	}
	if err := replace(drainFile(data), d); err != nil {
		return nil, fmt.Errorf("the run goes on, because the order cannot be stored: %w", err)
	}
	return d, nil
}
