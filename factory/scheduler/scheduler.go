// Package scheduler keeps one writer per area with leases that survive a crash (feature 3).
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
)

func init() {
	ports.Register("scheduler", "builtin", func(e ports.Env) (ports.Scheduler, error) {
		if e.Data == "" {
			return nil, errors.New("the scheduler needs a data folder")
		}
		// All routes of a factory share the folder above, because two routes can write to one repo.
		return Open(filepath.Dir(e.Data))
	})
}

// ttl is how long the areas of a dead router stay reserved for the restart of the same job.
const ttl = time.Minute

type lease struct {
	Job     string    `json:"job"`
	Areas   []string  `json:"areas"`
	Owner   string    `json:"owner"`
	Expires time.Time `json:"expires"`
}

// Leases is a file that all routers on this machine share.
// ponytail: one machine, one file. Routers on several machines need a database here.
type Leases struct {
	dir   string
	owner string
	alive *os.File // locked while this process lives, so that others can tell
	now   func() time.Time

	mu      sync.Mutex
	changed chan struct{} // closed when a lease of this process ends
}

func Open(dir string) (*Leases, error) {
	if err := os.MkdirAll(filepath.Join(dir, "routers"), 0o700); err != nil {
		return nil, err
	}
	l := &Leases{dir: dir, now: time.Now, changed: make(chan struct{})}
	ledger.Sweep(dir)
	old, _ := os.ReadDir(filepath.Join(dir, "routers"))
	for _, e := range old { // a young file may belong to a router that has not locked it yet
		if i, err := e.Info(); err == nil && time.Since(i.ModTime()) > ttl && !l.living(e.Name()) {
			os.Remove(filepath.Join(dir, "routers", e.Name()))
		}
	}
	f, err := os.CreateTemp(filepath.Join(dir, "routers"), "router-")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, err
	}
	l.owner, l.alive = filepath.Base(f.Name()), f
	return l, nil
}

// Close ends every lease of this process.
func (l *Leases) Close() error {
	err := l.edit(func(all []lease) []lease {
		return slices.DeleteFunc(all, func(x lease) bool { return x.Owner == l.owner })
	})
	os.Remove(l.alive.Name())
	return errors.Join(err, l.alive.Close())
}

// living asks the kernel, so neither a sleeping laptop nor a slow disk takes a lease away.
func (l *Leases) living(owner string) bool {
	if owner == l.owner {
		return true
	}
	name := filepath.Join(l.dir, "routers", filepath.Base(owner))
	f, err := os.Open(name)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true
	}
	return false
}

// edit changes the list while no other process can. A crash leaves the old or the new list.
func (l *Leases) edit(f func([]lease) []lease) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	lock, err := os.OpenFile(filepath.Join(l.dir, "leases.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	file := filepath.Join(l.dir, "leases.json")
	var all []lease
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &all)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", file, err)
	}
	return ledger.Replace(file, f(all))
}

// Acquire waits until no other job writes in areas, and then takes all of them or none.
// ponytail: a waiting job keeps its place among the parallel ones, and there is no queue order.
func (l *Leases) Acquire(ctx context.Context, job string, areas []string) (func(), error) {
	mine := lease{Job: job, Areas: slices.Clone(areas), Owner: l.owner}
	for {
		l.mu.Lock()
		changed := l.changed
		l.mu.Unlock()
		granted := false
		err := l.edit(func(all []lease) []lease {
			now := l.now()
			all = slices.DeleteFunc(all, func(x lease) bool {
				return !l.living(x.Owner) && (x.Job == job || !now.Before(x.Expires)) // the restart of a job takes its own lease over
			})
			for _, x := range all {
				if x.Job == job || overlap(x.Areas, areas) {
					return all
				}
			}
			granted = true
			mine.Expires = now.Add(ttl)
			return append(all, mine)
		})
		if err != nil {
			return nil, err
		}
		if granted {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("another job writes in the same area: %w", ctx.Err())
		case <-changed:
		case <-time.After(500 * time.Millisecond): // another process gives no signal
		}
	}
	stop := make(chan struct{})
	go func() { // the time only counts after a crash
		t := time.NewTicker(ttl / 4)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				l.edit(func(all []lease) []lease {
					for i := range all {
						if all[i].Job == job && all[i].Owner == l.owner {
							all[i].Expires = l.now().Add(ttl)
						}
					}
					return all
				})
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stop)
		l.edit(func(all []lease) []lease {
			return slices.DeleteFunc(all, func(x lease) bool { return x.Job == job && x.Owner == l.owner })
		})
		l.mu.Lock()
		close(l.changed)
		l.changed = make(chan struct{})
		l.mu.Unlock()
	}), nil
}

func overlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if touches(x, y) {
				return true
			}
		}
	}
	return false
}

// touches compares two areas "repo:scope". A scope is a file, a folder with a trailing slash, or a
// path.Match pattern. In doubt the answer is yes: one job then waits without need.
func touches(a, b string) bool {
	ra, sa, _ := strings.Cut(a, ":")
	rb, sb, _ := strings.Cut(b, ":")
	if !strings.EqualFold(ra, rb) {
		return false
	}
	pa, wa := fixed(sa)
	pb, wb := fixed(sb)
	switch {
	case !wa && !wb:
		// Nearly every change adds a line to the changelog or a guide. The forge merges those side by
		// side, and what it cannot merge is a conflict like any other, so nobody waits for a document.
		return sa == sb && !strings.EqualFold(path.Ext(sa), ".md")
	case !wa && !strings.HasSuffix(sb, "/"):
		ok, err := path.Match(sb, sa)
		return ok || err != nil
	case !wb && !strings.HasSuffix(sa, "/"):
		ok, err := path.Match(sa, sb)
		return ok || err != nil
	}
	return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
}

// fixed returns the part of a scope before its first wildcard, and whether it means more than one file.
func fixed(s string) (string, bool) {
	if i := strings.IndexAny(s, `*?[\`); i >= 0 {
		return s[:i], true
	}
	return s, s == "" || strings.HasSuffix(s, "/")
}
