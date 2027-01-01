// Package reserve keeps two factories with a data folder each off the same ticket. A reservation is a small empty
// commit under one ref for each ticket, in the first repo of the project. The server takes a push only when the new
// commit follows the one that it has, so one of two factories wins, and nothing here ever forces a push or deletes
// a ref.
//
// What is stored keeps three things apart, and none of them is ever concluded from another one: a commit that the
// server confirmed as ours, a commit that was written down before its push, and a commit of somebody else that was
// really read from the ref.
package reserve

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/factory/scratch"
)

const (
	// Refs is where the reservations are. A CI starts for branches and tags, and not for refs in this place.
	Refs = "refs/proofmill/tickets/"
	// Pause is the time between two renewals.
	Pause = 5 * time.Minute
	// Wait is how long a factory has to see the same commit of another one before it takes the ticket over. Five
	// renewals in a row can fail, for example during a restart of the server, and nobody loses a ticket.
	Wait = 30 * time.Minute
	// stale is how long a ticket without a request stays reserved when no job asks for it any more, for example
	// because a person closed it in the middle of the work.
	stale = 24 * time.Hour
)

// The records of this package.
const (
	Taken     = "reservation.taken"
	Refused   = "reservation.refused"
	TakenOver = "reservation.taken_over"
	WasLost   = "reservation.lost"
	GivenBack = "reservation.given_back"

	renewed = "renewed" // which is no record
)

// Event is the detail of these records.
type Event struct {
	Repo    string `json:"repo"`
	Commit  string `json:"commit"`            // on the ref
	Factory string `json:"factory,omitempty"` // the random name of the other factory
}

// Busy is the error of a ticket that another factory has. The package results knows its text.
type Busy struct {
	News bool // it is the first look that found this factory
}

func (*Busy) Error() string {
	return fmt.Sprintf("another factory has this ticket. This one looks again in each round, and takes it over when the other one gives it back or gives no sign for %d minutes (reserve_tickets)", int(Wait.Minutes()))
}

// Lost is the error of a step that was not done, because another factory took the ticket over. The package results
// knows its text.
type Lost struct{}

func (*Lost) Error() string {
	return "the reservation is lost, because another factory has taken the ticket over in the meantime. This one pushes, opens and merges nothing for it any more (reserve_tickets)"
}

// IsLost reports whether err says that another factory took the ticket over.
func IsLost(err error) bool { return errors.As(err, new(*Lost)) }

// Place is the repo with the reservation of a ticket.
type Place struct {
	Repo, URL string
	Env       []string // for git, also the credential
}

// Where names a repo by a hash of its address, which might hold a credential.
func Where(url string) string { return ledger.Print(url) }

// State is what a factory knows about the reservation of one ticket.
type State struct {
	Key   string `json:"key"`
	Repo  string `json:"repo"`
	Where string `json:"where"`

	// Held is the commit that the server confirmed as ours: it took the push, or a later read showed it.
	Held    string    `json:"held,omitempty"`
	Renewed time.Time `json:"renewed,omitzero"`
	// Pending is a commit that was written down before its push. It says nothing about who has the ticket.
	Pending *pending `json:"pending,omitempty"`
	// Seen is a commit of somebody else, read from the ref, and At the time of the first look at it.
	Seen string    `json:"seen,omitempty"`
	At   time.Time `json:"at,omitzero"`
	// Freed is the last commit with which this factory gave the ticket back.
	Freed string `json:"freed,omitempty"`
	Lost  bool   `json:"lost,omitempty"` // it was ours before Seen

	Told string    `json:"told,omitempty"` // the factory for which the log says already that it has the ticket
	Look bool      `json:"look,omitempty"` // somebody had the ticket before, and nobody has looked yet for what is left
	Open bool      `json:"open,omitempty"` // a request is open
	Done bool      `json:"done,omitempty"` // the job has ended for good, and the server does not know it yet
	Used time.Time `json:"used,omitzero"`  // when a job last asked for it
}

type pending struct {
	Commit string `json:"commit"`
	As     string `json:"as"` // the record that it becomes
}

// Mine reports whether the server confirmed the ticket as ours, as far as this factory knows.
func (s State) Mine() bool { return s.Held != "" }

// Store has the reservations of one factory, for all its projects. Every process of the factory may use it.
type Store struct {
	// Now is the clock. No time of another computer is ever compared with it.
	Now func() time.Time

	dir, name string
	record    func(action, job string, detail any) error
	push      func(context.Context, outgoing.Reservation) (unclear bool, err error)
}

// Open uses a folder below data, the data folder of the factory, and gives the factory its name when it has none.
func Open(data string, gate *outgoing.Gate, record func(action, job string, detail any) error) (*Store, error) {
	dir, err := filepath.Abs(filepath.Join(data, "reserve"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name, err := nameIn(dir)
	if err != nil {
		return nil, err
	}
	ledger.Sweep(dir)
	return &Store{Now: time.Now, dir: dir, name: name, record: record, push: gate.Reserve}, nil
}

var validName = regexp.MustCompile(`^[0-9a-f]{16}$`)

// nameIn returns the random name of the factory. It is made once, and two processes that start together agree on it.
func nameIn(dir string) (string, error) {
	file := filepath.Join(dir, "name")
	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		var b [8]byte
		rand.Read(b[:])
		tmp, remove, err := scratch.In(dir, "name-")
		if err != nil {
			return "", err
		}
		defer remove()
		fresh := filepath.Join(tmp, "name")
		if err := os.WriteFile(fresh, []byte(hex.EncodeToString(b[:])), 0o600); err != nil {
			return "", err
		}
		if err := os.Link(fresh, file); err != nil && !errors.Is(err, fs.ErrExist) { // the first one wins
			return "", err
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if name := strings.TrimSpace(string(raw)); validName.MatchString(name) {
		return name, nil
	}
	return "", fmt.Errorf("%s does not hold the random name of this factory: remove it, and the factory makes a new one and waits for the tickets that it had", file)
}

func (s *Store) file(p Place, key string) string {
	return filepath.Join(s.dir, ledger.Print(Where(p.URL), key)[:32])
}

func read(file string) (st State, err error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	} else if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s cannot be read: %w", file, err)
	}
	return st, nil
}

// State returns what is known about a ticket. It asks nobody.
func (s *Store) State(p Place, key string) (State, error) { return read(s.file(p, key) + ".json") }

// Mine returns the tickets that this factory has to care for: those that are confirmed as its own, and those
// whose last push got no answer.
func (s *Store) Mine() (list []State, err error) {
	files, err := filepath.Glob(filepath.Join(s.dir, "*.json"))
	for _, f := range files {
		st, bad := read(f)
		if err = errors.Join(err, bad); bad == nil && (st.Mine() || st.Pending != nil) {
			list = append(list, st)
		}
	}
	return list, err
}

// work is one look at the reservation of a ticket, while nobody else of this factory changes it.
type work struct {
	*Store
	p    Place
	key  string
	st   State
	git  string // a folder for the commits of this look
	tree string // without a file

	tip   string // the commit on the ref; empty: there is no ref
	owner string // of tip: the name of a factory, "" when the ticket is free, or unknown
}

const unknown = "unknown" // somebody wrote a commit that no factory writes

// with does one thing with a reservation.
func (s *Store) with(ctx context.Context, p Place, key string, do func(w *work) error) error {
	lock, err := os.OpenFile(s.file(p, key)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	w := &work{Store: s, p: p, key: key}
	if w.st, err = s.State(p, key); err != nil {
		return err
	}
	w.st.Key, w.st.Repo, w.st.Where = key, p.Repo, Where(p.URL)
	dir, remove, err := scratch.Dir("proofmill-reserve-")
	if err != nil {
		return err
	}
	defer remove()
	w.git = dir
	return do(w)
}

func (w *work) save() error { return ledger.Replace(w.file(w.p, w.key)+".json", w.st) }

func (w *work) run(ctx context.Context, stdin []byte, args ...string) (string, error) {
	out, err := patch.Git(ctx, w.git, w.p.Env, stdin, args...)
	return strings.TrimSpace(string(out)), err
}

var hash = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// look reads the ref. It decides what became of a push without an answer, and says whose the newest commit is.
func (w *work) look(ctx context.Context) error {
	ref := Refs + w.key
	if w.tree == "" {
		if _, err := w.run(ctx, nil, "init", "--quiet", "--bare", "."); err != nil {
			return err
		}
		tree, err := w.run(ctx, nil, "hash-object", "-w", "-t", "tree", "--stdin")
		if err != nil {
			return err
		}
		w.tree = tree
	}
	out, err := w.run(ctx, nil, "ls-remote", "--", w.p.URL, ref)
	if err != nil {
		return err
	}
	w.tip, w.owner = "", ""
	for line := range strings.Lines(out) { // a pattern of ls-remote also fits longer names
		if tip, name, _ := strings.Cut(strings.TrimSpace(line), "\t"); name == ref {
			w.tip = tip
		}
	}
	if w.tip != "" {
		if !hash.MatchString(w.tip) {
			return errors.New("the server does not name the commit of the reservation")
		}
		if _, err := w.run(ctx, nil, "fetch", "--quiet", "--depth", "1", "--no-tags", "--", w.p.URL, ref); err != nil {
			return err
		}
		if w.tip, err = w.run(ctx, nil, "rev-parse", "--verify", "FETCH_HEAD"); err != nil { // perhaps a newer one
			return err
		}
		if w.owner, err = w.named(ctx); err != nil {
			return err
		}
	}
	if sent := w.st.Pending; sent != nil { // this read decides about it
		if sent.Commit == w.tip {
			return w.confirm(*sent)
		}
		w.st.Pending = nil
		return w.save()
	}
	return nil
}

// named reads the newest commit and returns the name of its factory. Nothing else of its text is used.
func (w *work) named(ctx context.Context) (string, error) {
	if kind, err := w.run(ctx, nil, "cat-file", "-t", w.tip); err != nil || kind != "commit" {
		return unknown, err
	}
	message, err := w.run(ctx, nil, "log", "-1", "--no-show-signature", "--format=%B", w.tip)
	if err != nil {
		return "", err
	}
	name, ok := strings.CutPrefix(message, w.key)
	if ok && name == "" {
		return "", nil
	}
	if name, ok = strings.CutPrefix(name, " "); ok && validName.MatchString(name) {
		return name, nil
	}
	return unknown, nil
}

// send puts a new commit on top of the newest one. Before the push it is written down, so that a crash or a lost
// answer leaves no doubt about it. Until the server took it, everything else that is known stays as it is.
func (w *work) send(ctx context.Context, as string) error {
	r := outgoing.Reservation{Dir: w.git, Env: w.p.Env, URL: w.p.URL, Key: w.key, Name: w.name, After: w.tip}
	if as == GivenBack {
		r.Name = ""
	}
	commit, err := w.run(ctx, []byte(r.Text(w.tree)), "hash-object", "-w", "-t", "commit", "--stdin")
	if err != nil {
		return err
	}
	r.Commit = commit
	sent := pending{commit, as}
	w.st.Pending = &sent
	if err := w.save(); err != nil {
		return err
	}
	switch unclear, err := w.push(ctx, r); {
	case err == nil:
		return w.confirm(sent)
	case unclear:
		return err // the next read of the ref decides
	default:
		w.st.Pending = nil
		return errors.Join(err, w.save())
	}
}

// confirm stores a commit that the server has.
func (w *work) confirm(sent pending) error {
	w.st.Pending = nil
	w.tip, w.owner = sent.Commit, w.name
	if sent.As == GivenBack {
		w.owner = ""
		w.st = State{Key: w.st.Key, Repo: w.st.Repo, Where: w.st.Where, Freed: sent.Commit, Look: w.st.Look}
	} else {
		w.st.Held, w.st.Renewed = sent.Commit, w.Now()
		if sent.As != renewed {
			w.st.Used, w.st.Seen, w.st.At, w.st.Told = w.Now(), "", time.Time{}, ""
			w.st.Lost, w.st.Open, w.st.Done = false, false, false
		}
	}
	if err := w.save(); err != nil || sent.As == renewed {
		return err
	}
	return w.record(sent.As, w.key, Event{Repo: w.p.Repo, Commit: sent.Commit})
}

// lose stores that the ref shows a commit of somebody else, although we had the ticket.
func (w *work) lose() error {
	w.st.Held, w.st.Renewed, w.st.Open, w.st.Done, w.st.Look, w.st.Told = "", time.Time{}, false, false, false, ""
	w.st.Seen, w.st.At, w.st.Lost = w.tip, w.Now(), true
	return errors.Join(w.save(), w.record(WasLost, w.key, Event{Repo: w.p.Repo, Commit: w.tip, Factory: w.owner}))
}

// inUse are the words of a server that has two pushes at the same moment. A short time later it knows who won.
var inUse = regexp.MustCompile(`(?i)cannot lock ref|unable to (lock|create)|failed to update ref|incorrect old value|reference already exists`)

const attempts = 6

// settle does one thing with the newest commit, and again when somebody else was faster. do looks at w.tip.
func (w *work) settle(ctx context.Context, do func() error) error {
	var last error
	for try := range attempts {
		before := w.tip
		if err := w.look(ctx); err != nil {
			return fmt.Errorf("the reservation of the ticket cannot be read, so nothing is done for it: %w", err)
		}
		if last != nil && w.tip == before && !inUse.MatchString(last.Error()) {
			break // nobody was faster, so the server does not want it
		}
		err := do()
		if !errors.Is(err, outgoing.ErrRefused) {
			if err != nil && w.st.Pending != nil {
				return fmt.Errorf("the server did not say whether it took the reservation of the ticket, so nothing is done for it: %w", err)
			}
			return err
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond << try):
		}
	}
	return ports.Final(fmt.Errorf("the server does not accept the reservation of the ticket: %w", last))
}

// Take reserves a ticket for a job, and returns a *Busy when another factory has it. With look, somebody else had
// the ticket before, and the caller has to look for what is left of that and then to call Looked.
func (s *Store) Take(ctx context.Context, p Place, key string) (look bool, err error) {
	err = s.with(ctx, p, key, func(w *work) error {
		defer func() { look = w.st.Look }()
		return w.settle(ctx, func() error {
			if w.st.Mine() && w.tip == w.st.Held {
				w.st.Used, w.st.Done = w.Now(), false
				if age := w.Now().Sub(w.st.Renewed); age >= 0 && age < Pause {
					return w.save()
				}
				return w.send(ctx, renewed)
			}
			if w.tip == "" { // also when a person deleted the ref: the server still takes only one first commit
				w.st.Held = ""
				return w.send(ctx, Taken)
			}
			if w.st.Mine() {
				if err := w.lose(); err != nil {
					return err
				}
			}
			now, as := w.Now(), TakenOver
			if w.owner == "" {
				as = Taken
			} else if w.st.Seen != w.tip || now.Before(w.st.At) { // a clock that went back says nothing
				w.st.Seen, w.st.At = w.tip, now
				return w.busy()
			} else if now.Sub(w.st.At) < Wait {
				return w.busy()
			}
			w.st.Look = w.st.Look || w.tip != w.st.Freed
			return w.send(ctx, as)
		})
	})
	return look, err
}

// busy records once for each factory that it has the ticket.
func (w *work) busy() error {
	news := w.st.Told != w.owner
	w.st.Told = w.owner
	if err := w.save(); err != nil {
		return err
	}
	if news {
		if err := w.record(Refused, w.key, Event{Repo: w.p.Repo, Commit: w.tip, Factory: w.owner}); err != nil {
			return err
		}
	}
	return &Busy{News: news}
}

// Renew puts a new commit on top of our last one. Without an error the ticket is ours at this moment. An error
// means that it is not, or that nobody can tell.
func (s *Store) Renew(ctx context.Context, p Place, key string) error {
	return s.renew(ctx, p, key, func(st *State) { st.Used = s.Now() }, false)
}

// Keep is Renew for a request that was opened before the project had reservations: when nobody ever reserved its
// ticket, this does it now.
func (s *Store) Keep(ctx context.Context, p Place, key string) error {
	return s.renew(ctx, p, key, func(*State) {}, true)
}

func (s *Store) renew(ctx context.Context, p Place, key string, note func(*State), first bool) error {
	return s.with(ctx, p, key, func(w *work) error {
		return w.settle(ctx, func() error {
			switch {
			case !w.st.Mine() && first && w.tip == "" && w.st.Seen == "":
				return w.send(ctx, Taken)
			case !w.st.Mine():
				if w.tip != "" && w.tip != w.st.Seen {
					w.st.Seen, w.st.At = w.tip, w.Now()
					if err := w.save(); err != nil {
						return err
					}
				}
				return w.st.Gone()
			case w.tip == w.st.Held || w.tip == "":
				note(&w.st)
				return w.send(ctx, renewed)
			}
			if err := w.lose(); err != nil {
				return ports.Final(fmt.Errorf("%w; %w", &Lost{}, err))
			}
			return w.st.Gone()
		})
	})
}

// Gone says why the ticket is not ours, or nil. Only a commit that was read says that another factory has it, and
// only a ticket that was ours can be lost.
func (s State) Gone() error {
	switch {
	case s.Mine():
		return nil
	case s.Lost:
		return ports.Final(&Lost{})
	case s.Seen != "":
		return ports.Final(&Busy{})
	}
	return ports.Final(errors.New("this factory has no reservation of the ticket, so the step is not done"))
}

// Looked says that nothing of the factory before stands in the way.
func (s *Store) Looked(ctx context.Context, p Place, key string) error {
	return s.change(ctx, p, key, func(st *State) { st.Look = false })
}

// Opened says that a request of the ticket is open, so the reservation stays until that is over.
func (s *Store) Opened(ctx context.Context, p Place, key string) error {
	return s.change(ctx, p, key, func(st *State) { st.Open = true })
}

func (s *Store) change(ctx context.Context, p Place, key string, do func(*State)) error {
	return s.with(ctx, p, key, func(w *work) error {
		do(&w.st)
		return w.save()
	})
}

// Free marks the ticket as free, with a commit on top of our last one. When the server does not answer, Tend tries
// it again. It does nothing when the ticket is not ours.
func (s *Store) Free(ctx context.Context, p Place, key string) error {
	return s.with(ctx, p, key, func(w *work) error {
		if !w.st.Mine() && w.st.Pending == nil {
			return nil
		}
		w.st.Done = true
		if err := w.save(); err != nil {
			return err
		}
		return w.settle(ctx, func() error {
			switch {
			case !w.st.Mine():
				return nil
			case w.tip == "": // nothing says that it is taken
				w.st = State{Key: w.st.Key, Repo: w.st.Repo, Where: w.st.Where, Look: w.st.Look}
				return w.save()
			case w.tip != w.st.Held:
				return w.lose()
			}
			return w.send(ctx, GivenBack)
		})
	})
}

// Tend is the regular care for a ticket of this factory: it renews the reservation, or gives it back when the job
// has ended or when nobody asked for the ticket for a long time.
func (s *Store) Tend(ctx context.Context, p Place, key string) error {
	st, err := s.State(p, key)
	if err != nil {
		return err
	}
	if st.Done || st.Mine() && !st.Open && s.Now().Sub(st.Used) > stale {
		return s.Free(ctx, p, key)
	}
	err = s.renew(ctx, p, key, func(*State) {}, false)
	if now, bad := s.State(p, key); err != nil && bad == nil && !now.Mine() && now.Pending == nil {
		return nil // it is lost, which the log has, or the push without an answer never arrived
	}
	return err
}
