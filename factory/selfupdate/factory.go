package selfupdate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/control"
)

// This file is the seam to the factory: how the updater sees that nothing would be lost, how it sees a
// sign of life, and how it ends and starts the program. A better way to drain the factory or to ask
// whether it lives replaces quiet or alive, and nothing else.

var (
	look    = 5 * time.Second
	grace   = 2 * time.Minute  // for the first sign of life
	ending  = 2 * time.Minute  // from the friendly signal to the hard one
	silence = 10 * time.Minute // a round that is so late does not come any more
)

// watching returns what the running factory says about itself, or nil. Watching alone can return the file of a
// killed factory, while a panel looks at the lock in the same moment. So the process has to be there too.
func watching(data string) *control.Watch {
	w := control.Watching(data)
	if w == nil || w.PID < 2 || errors.Is(syscall.Kill(w.PID, 0), syscall.ESRCH) {
		return nil
	}
	return w
}

// quiet reports whether the factory followed the order to stop and no job works any more. Then ending
// the process loses nothing.
func quiet(data string) bool {
	w := watching(data)
	return w == nil || !w.Working && w.Next.IsZero()
}

// alive reports whether the factory gives a sign of life. The lock behind Watching is held by a live
// process, and between two rounds the time of the next one must not be long over.
// ponytail: a round that hangs in the middle looks alive, until watch.json says when its loop last ran.
func alive(data string) bool {
	w := watching(data)
	return w != nil && (w.Working || w.Next.IsZero() || time.Since(w.Next) < silence)
}

// errDrained ends an updater, and the next one goes on with the watch.
var errDrained = errors.New("somebody drained the factory, so only a person starts it, and the watch goes on then")

// failing reports whether the last round of the factory failed.
func failing(data string) bool {
	w := watching(data)
	return w != nil && w.Failures > 0
}

// errNoLife is the fault of the version. Every other error of start is one of this machine.
var errNoLife = errors.New("it gave no sign of life")

// running returns the processes of the factory: the one that holds the lock, and each with the same
// command line, because one that hangs at its start holds no lock yet.
func (u *updater) running() (pids []int, err error) {
	all, err := processes()
	if err != nil {
		return nil, err
	}
	command := strings.Join(append([]string{u.Program}, u.Args...), " ")
	w := watching(u.Data)
	for pid, args := range all {
		if pid < 2 {
			continue
		}
		// Its file may be old, and the number may belong to another program by now.
		keeps := w != nil && w.PID == pid && strings.Contains(args, filepath.Base(u.Program))
		if args == command || keeps {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// reserve is the free disk that has to be left for the build and the new data. The tests need less.
var reserve = uint64(2 << 30)

// processes returns the command line of each process that this user may see. Linux tells it in /proc, because
// the ps of a small system such as Alpine does not know the options.
func processes() (map[int]string, error) {
	all := map[int]string{}
	if runtime.GOOS == "linux" {
		files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, file := range files {
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(file)))
			b, gone := os.ReadFile(file)
			if err == nil && gone == nil && len(b) > 0 { // a process without one is of the kernel, or it has ended
				all[pid] = strings.ReplaceAll(strings.TrimSuffix(string(b), "\x00"), "\x00", " ")
			}
		}
		if all[os.Getpid()] == "" {
			return nil, errors.New("/proc does not show the running processes")
		}
		return all, nil
	}
	out, err := exec.Command("ps", "-axwwo", "pid=,args=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	for line := range strings.Lines(string(out)) {
		number, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		if pid, err := strconv.Atoi(number); err == nil {
			all[pid] = strings.TrimSpace(args)
		}
	}
	return all, nil
}

// end ends every process of the factory. Whoever calls it knows that no work is lost, or that the work
// is not wanted.
func (u *updater) end(ctx context.Context) error {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		pids, err := u.running()
		if err != nil {
			return err
		}
		for _, pid := range pids {
			syscall.Kill(pid, sig)
		}
		for until := time.Now().Add(ending); len(pids) > 0 && time.Now().Before(until); {
			sleep(ctx, look/10)
			if pids, err = u.running(); err != nil {
				return err
			}
		}
		if len(pids) == 0 {
			return nil
		}
	}
	return errors.New("the factory does not end")
}

// hold keeps every run away from the data folder, also one that somebody else starts, until it is closed.
// It waits for a process that dies: Linux takes its command line away before its files, so for a moment ps does
// not show the factory any more, and the factory still holds the lock.
func (u *updater) hold(ctx context.Context) (lock *os.File, err error) {
	for until := time.Now().Add(ending); ; sleep(ctx, look/10) {
		lock, err = flock(filepath.Join(u.Data, "run.lock"))
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(until) || ctx.Err() != nil {
			return lock, err
		}
	}
}

func flock(file string) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s is in use: %w", file, err)
	}
	return f, nil
}

// start starts the factory when it does not run yet, and waits for its first sign of life. The process
// lives on when the updater ends.
func (u *updater) start(ctx context.Context) error {
	pids, err := u.running()
	if err != nil {
		return err
	}
	gone := make(chan struct{})
	if len(pids) == 0 {
		out, err := os.OpenFile(filepath.Join(u.dir, "factory.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer out.Close()
		c := exec.Command(u.Program, u.Args...)
		c.Stdout, c.Stderr, c.SysProcAttr = out, out, &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			return err
		}
		go func() { c.Wait(); close(gone) }()
	}
	for until := time.Now().Add(grace); time.Now().Before(until) && ctx.Err() == nil; sleep(ctx, look/10) {
		if alive(u.Data) {
			return nil
		}
		select {
		case <-gone:
			// Somebody else may have been faster, and then that process is the factory.
			if pids, err := u.running(); err != nil || len(pids) == 0 {
				return errors.Join(fmt.Errorf("%w and ended at once", errNoLife), err)
			}
		default:
		}
	}
	return cmp.Or(ctx.Err(), errNoLife)
}

// install puts the program at from in the place of the factory, as a whole or not at all.
func (u *updater) install(from string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return replace(u.Program, b, 0o755)
}

func replace(file string, b []byte, mode fs.FileMode) error {
	part := file + ".next"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(part, file)
}

// names returns what is in the data folder, without copies, locks and what a run throws away itself.
func names(data string) (all []string, err error) {
	list, err := os.ReadDir(data)
	for _, e := range list {
		n := e.Name()
		if !strings.HasPrefix(n, "backup-") && !strings.HasSuffix(n, ".lock") && n != "scratch" && n != "watch.json" {
			all = append(all, n)
		}
	}
	return all, err
}

// state reports whether a file of the data folder is the memory of the factory about its own work. Only
// that goes back. The log, the settings, the logins and the orders of people stay as they are now.
func state(name string) bool {
	return name == "format" || name == "leases.json" || name == "requests.json" || strings.HasPrefix(name, "route-")
}

func states(data string) ([]string, error) {
	all, err := names(data)
	return slices.DeleteFunc(all, func(n string) bool { return !state(n) }), err
}

// clone copies files and folders with their rights into the folder to. macOS shares the blocks, so a
// copy needs hardly any room there.
func clone(to string, from ...string) error {
	if len(from) == 0 {
		return nil
	}
	flags := "-RPp"
	if runtime.GOOS == "darwin" {
		flags = "-cRPp"
	}
	out, err := exec.Command("cp", append(append([]string{flags}, from...), to)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// room fails when the disk could not hold a whole copy of the data folder and two gigabytes more.
func room(dir, data string) error {
	list, err := names(data)
	if err != nil {
		return err
	}
	need := reserve
	for _, n := range list {
		err := filepath.WalkDir(filepath.Join(data, n), func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) { // the factory works while we count
					return nil
				}
				return err
			}
			if i, err := d.Info(); err == nil && i.Mode().IsRegular() {
				need += uint64(i.Size())
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return err
	}
	if have := s.Bavail * uint64(s.Bsize); have < need {
		return fmt.Errorf("a copy of the data needs %d MB of free disk, and there are %d", need>>20, have>>20)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
