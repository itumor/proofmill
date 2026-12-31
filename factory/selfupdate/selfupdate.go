// Package selfupdate is the command proofmill-update. It puts a newer version of the factory in place, watches it, and goes back when
// the new one is worse. It does at most one update and ends, so a timer starts it every few minutes. A
// killed one goes on at the step where it was.
//
// It removes nothing: the old programs, the copies of the data and what a bad version left all stay.
package selfupdate

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
)

// me is the actor in the audit log and in the order to stop.
const me = "proofmill-update"

// settings is the file update.json. Only a person writes it.
type settings struct {
	On           bool           `json:"on"`            // off without it
	Source       string         `json:"source"`        // address of the repo for git
	Branch       string         `json:"branch"`        // main without it
	Checks       string         `json:"checks"`        // address of the repo in the API of GitHub
	MinChecks    int            `json:"min_checks"`    // how many checks must have passed at least
	Program      string         `json:"program"`       // the file of the factory
	Args         []string       `json:"args"`          // how it runs
	Data         string         `json:"data"`          // its data folder
	Trial        []string       `json:"trial"`         // a command that does a trial job; {program} and {folder} are filled in
	WatchMinutes int            `json:"watch_minutes"` // 30 without it
	BusyMinutes  int            `json:"busy_minutes"`  // how long running jobs may take to their end, 120 without it
	Breaker      map[string]any `json:"breaker"`       // thresholds as in features.breaker of factory.yaml
}

// memory is the file state.json. It is written before each step, so that the next updater goes on there.
type memory struct {
	Step    string    `json:"step"` // "" when no update is under way
	Old     string    `json:"old,omitempty"`
	New     string    `json:"new,omitempty"`
	Began   time.Time `json:"began,omitzero"`   // of the last update, for one a day
	Started time.Time `json:"started,omitzero"` // the first sign of life of the version of this step
	Folder  string    `json:"folder,omitempty"` // of this update
	Copy    string    `json:"copy,omitempty"`   // of the data, complete
	First   int       `json:"first,omitempty"`  // record of the log before the update
	Seq     int       `json:"seq,omitempty"`    // the last record of the old version, and its hash
	Hash    string    `json:"hash,omitempty"`
	Tried   bool      `json:"tried,omitempty"` // the trial job passed
	Held    bool      `json:"held,omitempty"`  // the old version starts no job until a person looked
	Down    bool      `json:"down,omitempty"`  // a person knows that nothing runs
	Bad     []string  `json:"bad,omitempty"`   // versions that were taken back
	Untold  []record  `json:"untold,omitempty"`
}

// record waits here until it is in the audit log.
type record struct {
	Action string            `json:"action"`
	Detail map[string]string `json:"detail"`
}

type updater struct {
	settings
	dir string
	s   memory
}

// Tests make a minute short, and end the process at a named point.
var (
	minute = time.Minute
	day    = 24 * time.Hour
	at     = func(point string) {}
)

// Main is the whole command.
func Main() {
	dir := flag.String("dir", "", "folder with update.json; the updater keeps everything else there too")
	flag.Parse()
	if err := update(context.Background(), *dir); err != nil {
		fmt.Fprintln(os.Stderr, me+":", err)
		os.Exit(1)
	}
}

func update(ctx context.Context, dir string) error {
	u, err := load(dir)
	if err != nil {
		return err
	}
	lock, err := flock(filepath.Join(u.dir, "update.lock"))
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil // the one before still works
	} else if err != nil {
		return err
	}
	defer lock.Close()
	b, err := os.ReadFile(filepath.Join(u.dir, "state.json"))
	if err == nil {
		err = json.Unmarshal(b, &u.s)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("state.json: %w", err)
	}
	u.log()
	// An update that has begun comes to its end, also when somebody turned the setting off.
	steps := map[string]func(context.Context) error{"": u.choose, "stop": u.stop, "swap": u.swap, "watch": u.watch, "back": u.back, "return": u.comeBack}
	for first := true; first || u.s.Step != ""; first = false {
		step := steps[u.s.Step]
		if step == nil {
			return fmt.Errorf("state.json has the unknown step %q", u.s.Step)
		}
		if err := step(ctx); errors.Is(err, errDrained) {
			fmt.Println(err)
			return nil
		} else if err != nil {
			return err
		}
	}
	return nil
}

func load(dir string) (*updater, error) {
	dir, err := filepath.EvalSymlinks(cmp.Or(dir, "."))
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "update.json"))
	if err != nil {
		return nil, err
	}
	u := &updater{dir: dir, settings: settings{WatchMinutes: 30, BusyMinutes: 120}}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&u.settings); err != nil {
		return nil, fmt.Errorf("update.json: %w", err)
	}
	inside := func(a, b string) bool { r, err := filepath.Rel(b, a); return err == nil && filepath.IsLocal(r) }
	switch {
	case u.Source == "" || u.Checks == "" || u.MinChecks == 0 || len(u.Trial) == 0:
		err = errors.New("source, checks, min_checks and trial must be set")
	case !filepath.IsAbs(u.Program) || !filepath.IsAbs(u.Data):
		err = errors.New("program and data must be absolute paths")
	case !slices.Contains(u.Args, u.Data) && !slices.Contains(u.Args, "--data="+u.Data):
		err = errors.New("args must name the same data folder as data")
	case inside(u.Data, dir) || inside(dir, u.Data):
		err = errors.New("the folder of the updater and the data folder must lie apart")
	case u.MinChecks < 1 || u.WatchMinutes < 1 || u.BusyMinutes < 1:
		err = errors.New("min_checks, watch_minutes and busy_minutes must be positive")
	}
	if err != nil {
		return nil, fmt.Errorf("update.json: %w", err)
	}
	u.Checks, u.Branch = strings.TrimSuffix(u.Checks, "/"), cmp.Or(u.Branch, "main")
	return u, nil
}

// save goes to a step. With an action it also tells people and the audit log what happened.
func (u *updater) save(step, action, text string) error {
	u.s.Step = step
	if action != "" {
		fmt.Println(text)
		u.s.Untold = append(u.s.Untold, record{action, map[string]string{"old": u.s.Old, "new": u.s.New, "text": text}})
	}
	b, err := json.MarshalIndent(u.s, "", "  ")
	if err == nil {
		err = replace(filepath.Join(u.dir, "state.json"), b, 0o600)
	}
	if err == nil && action != "" {
		u.log()
	}
	return err
}

// log writes the waiting records into the audit log. They wait until it is sure which log counts. A
// record can come twice after a crash, and never not at all.
func (u *updater) log() {
	for len(u.s.Untold) > 0 && u.s.Step != "back" {
		log, err := audit.Open(audit.File(u.Data))
		if err == nil {
			_, err = log.Append(me, u.s.Untold[0].Action, "", u.s.Untold[0].Detail)
		}
		if err == nil {
			u.s.Untold = u.s.Untold[1:]
			err = u.save(u.s.Step, "", "")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "the audit log does not say yet what happened:", err)
			return
		}
	}
}

// choose looks for a version to take, and builds it while the old one still works.
func (u *updater) choose(ctx context.Context) error {
	switch {
	case !u.On:
		fmt.Println("updates are off")
		return nil
	case time.Since(u.s.Began) < day:
		fmt.Println("there was an update in the last 24 hours")
		return nil
	case watching(u.Data) == nil || control.Stopped(u.Data) != nil:
		fmt.Println("the factory does not work, and only a person starts it")
		return nil
	}
	old, err := revision(u.Program)
	if err != nil {
		return err
	}
	sha, why, err := u.newer(ctx, old)
	if err != nil {
		return err
	}
	if sha == "" {
		fmt.Println("no update:", why)
		return nil
	}
	if err := room(u.dir, u.Data); err != nil {
		return err
	}
	log, err := audit.Open(audit.File(u.Data))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	folder := filepath.Join(u.dir, "updates", now.Format("20060102-150405.000")+"-"+sha[:12])
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	u.s = memory{Old: old, New: sha, Began: now, Folder: folder, Bad: u.s.Bad, Untold: u.s.Untold}
	u.s.First, _ = log.Checkpoint()
	if err := u.save("", "", ""); err != nil { // a build that fails counts for the day too
		return err
	}
	if err := u.build(ctx, sha, filepath.Join(folder, "new")); err != nil {
		return err
	}
	b, err := os.ReadFile(u.Program)
	if err == nil {
		err = replace(filepath.Join(folder, "old"), b, 0o700)
	}
	if err != nil {
		return err
	}
	at("built")
	return u.save("stop", "update.began", fmt.Sprintf("The factory updates itself from %.12s to %.12s as soon as its running jobs have ended.", old, sha))
}

// stop waits until no job works, ends the old version and copies the data.
func (u *updater) stop(ctx context.Context) error {
	putOff := func(why string) error { return u.putOff("return", why) }
	if err := u.order(false); err != nil {
		return err
	}
	at("ordered")
	until := u.s.Began.Add(time.Duration(u.BusyMinutes) * minute)
	for ; !quiet(u.Data); sleep(ctx, look) {
		if control.Stopped(u.Data) == nil {
			return putOff("a person started the factory again")
		}
		if time.Now().After(until) {
			return putOff("its jobs did not end in time")
		}
	}
	if err := u.end(ctx); err != nil {
		return putOff(err.Error())
	}
	at("ended")
	lock, err := u.hold(ctx)
	if err != nil { // a run that somebody started in the panel, for example
		return putOff(err.Error())
	}
	defer lock.Close()
	log, err := audit.Open(audit.File(u.Data))
	if err != nil {
		return putOff(err.Error())
	}
	list, err := names(u.Data)
	if err != nil {
		return putOff(err.Error())
	}
	for i := range list {
		list[i] = filepath.Join(u.Data, list[i])
	}
	to, err := os.MkdirTemp(u.s.Folder, "data-") // a new one, because half a copy may be there
	if err != nil {
		return putOff(err.Error())
	}
	if err := clone(to, list...); err != nil {
		return putOff(err.Error())
	}
	at("copied")
	u.s.Copy = to
	u.s.Seq, u.s.Hash = log.Checkpoint()
	if err := u.save("swap", "", ""); err != nil {
		return err
	}
	at("stopped")
	return nil
}

// putOff ends an update that is nobody's fault. The version may be tried again on another day.
func (u *updater) putOff(step, why string) error {
	return u.save(step, "update.put_off", fmt.Sprintf("The update to %.12s did not happen, and the old version goes on: %s.", u.s.New, why))
}

// swap puts the new program in place. Nothing works yet, because the order to stop still holds.
func (u *updater) swap(ctx context.Context) error {
	if control.Stopped(u.Data) == nil { // this updater goes on after a crash, and a person was faster
		if is, err := revision(u.Program); err == nil && is == u.s.New {
			return u.save("watch", "", "")
		}
		return u.putOff("return", "a person started the factory again")
	}
	if err := u.exchange(ctx, "new", func() error { return nil }); err != nil {
		return u.putOff("back", err.Error())
	}
	at("swapped")
	return u.save("watch", "", "")
}

// exchange ends what runs, puts the program new or old in place, and lets do change the data.
func (u *updater) exchange(ctx context.Context, program string, do func() error) error {
	if err := u.end(ctx); err != nil {
		return err
	}
	lock, err := u.hold(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	u.s.Started = time.Time{}
	if err := u.install(filepath.Join(u.s.Folder, program)); err != nil {
		return err
	}
	return do()
}

// watch lets the new version work and decides whether it stays.
func (u *updater) watch(ctx context.Context) error {
	bad := func(why string) error {
		u.s.Bad = append(u.s.Bad, u.s.New)
		return u.save("back", "update.failed", fmt.Sprintf("Version %.12s is taken back and never tried again: %s.", u.s.New, why))
	}
	if u.s.Started.IsZero() {
		if err := u.start(ctx); errors.Is(err, errNoLife) {
			return bad(err.Error())
		} else if err != nil {
			return u.putOff("back", err.Error())
		}
		at("started")
		u.s.Started = time.Now().UTC()
		if err := u.save("watch", "", ""); err != nil {
			return err
		}
	} else if control.Drained(u.Data) {
		return u.rest()
	}
	err := u.release(ctx)
	if why := u.tripped(); why != "" { // first, because a log that the new version damaged is its fault
		return bad(why)
	} else if err != nil {
		return u.putOff("back", err.Error())
	}
	at("released")
	ctx, cancel := context.WithCancel(ctx)
	trial := make(chan error, 1)
	if u.s.Tried {
		trial = nil
	} else {
		go func() { trial <- u.trial(ctx) }()
		defer func() {
			if trial != nil {
				<-trial
			}
		}()
	}
	defer cancel()
	span := time.Duration(u.WatchMinutes) * minute
	for until := u.s.Started.Add(span); ; {
		if !alive(u.Data) {
			if control.Drained(u.Data) {
				return u.rest()
			}
			return bad(errNoLife.Error())
		}
		stopped := control.Stopped(u.Data) != nil
		if stopped { // by a person, and a factory that does nothing proves nothing
			until = time.Now().Add(span)
		}
		fails := failing(u.Data)
		if fails && time.Now().After(until.Add(span)) { // a tracker that is down for a moment is no reason
			return bad("its rounds fail one after the other")
		}
		if why := u.tripped(); why != "" {
			return bad(why)
		}
		if u.s.Tried && !stopped && !fails && time.Now().After(until) {
			at("watched")
			return u.save("", "update.stays", fmt.Sprintf("The factory runs version %.12s now, and the watch of %d minutes found nothing wrong.", u.s.New, u.WatchMinutes))
		}
		select {
		case err := <-trial:
			trial = nil
			if err != nil {
				return bad("the trial job failed: " + err.Error())
			}
			u.s.Tried = true
			if err := u.save("watch", "", ""); err != nil {
				return err
			}
		case <-time.After(look):
		}
	}
}

// rest leaves the watch open after a person drained the new version. That is no fault of it, and what the drain
// saved must not move aside. The time of the watch begins again when the factory runs again.
func (u *updater) rest() error {
	u.s.Started = time.Now().UTC()
	return cmp.Or(u.save("watch", "", ""), errDrained)
}

// tripped says why the breaker ends the new version, or "". It counts everything since the update. A log
// that cannot be counted is no proof that all is well.
func (u *updater) tripped() string {
	file := audit.File(u.Data)
	if _, problem, err := audit.Verify(file, u.s.Seq, u.s.Hash); err != nil || problem != "" {
		return "its audit log is damaged"
	}
	recs, err := audit.Read(file)
	if err != nil || len(recs) < u.s.Seq {
		return "its audit log is damaged"
	}
	b := control.BreakerOf(u.Breaker)
	b.Minutes = max(b.Minutes, int(time.Since(u.s.Started).Minutes())+1)
	all, err := b.Read(recs[u.s.Seq:], time.Now())
	if err != nil {
		return "the breaker cannot count: " + err.Error()
	}
	for _, r := range all {
		if r.Trips() {
			return "the breaker tripped, " + r.String()
		}
	}
	return ""
}

// trial does the trial job. It is a command of the person, and its end decides.
func (u *updater) trial(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, max(30, time.Duration(u.WatchMinutes))*time.Minute)
	defer cancel()
	fill := strings.NewReplacer("{program}", u.Program, "{folder}", u.s.Folder)
	var args []string
	for _, a := range u.Trial {
		args = append(args, fill.Replace(a))
	}
	out, err := os.OpenFile(filepath.Join(u.s.Folder, "trial.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	// The trial inherits the lock. So the trial of an updater that was killed comes to its end first.
	lock, err := flock(filepath.Join(u.s.Folder, "trial.lock"))
	for ; errors.Is(err, syscall.EWOULDBLOCK) && ctx.Err() == nil; lock, err = flock(filepath.Join(u.s.Folder, "trial.lock")) {
		sleep(ctx, look)
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	c.Dir, c.Stdout, c.Stderr, c.ExtraFiles = u.s.Folder, out, out, []*os.File{lock}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	return c.Run()
}

// back ends the new version and brings back the old program and what the factory remembered.
func (u *updater) back(ctx context.Context) error {
	if err := u.order(true); err != nil {
		return err
	}
	if err := u.exchange(ctx, "old", u.restore); err != nil {
		return u.down(err)
	}
	at("restored")
	text := fmt.Sprintf("The factory runs the old version %.12s again, with its data from before the update. What %.12s left is in %s.", u.s.Old, u.s.New, u.aside())
	if u.s.Held {
		text += " The new version had damaged the audit log, so the log from before counts and no job starts until a person has looked and starts the factory."
	}
	return u.save("return", "update.went_back", text)
}

// aside is where the data of a bad version goes. It is in the data folder, because only there a move
// cannot fail half-way, and every version leaves a folder with this name alone.
func (u *updater) aside() string {
	return filepath.Join(u.Data, "backup-update-"+filepath.Base(u.s.Folder))
}

// restore brings the state from before back. Everything is copied before anything moves, and a second
// call after a crash does all of it again: what is there then moves aside too, so nothing is lost.
//
// The audit log stays: the money that was spent, the requests that were opened and the orders of people
// are true, whichever version wrote them. Only a log that was cut or changed is replaced by the one from
// before. The damaged one is kept as a whole, and because its last records count for no limit then, the
// old version starts no job until a person has looked.
func (u *updater) restore() error {
	log := audit.File(u.Data)
	_, problem, err := audit.Verify(log, u.s.Seq, u.s.Hash)
	if err != nil {
		return err
	}
	if problem != "" && !u.s.Held {
		u.s.Held = true
		if err := u.save("back", "", ""); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(u.aside(), 0o700); err != nil {
		return err
	}
	left, err := os.MkdirTemp(u.aside(), "left-")
	if err != nil {
		return err
	}
	part, err := os.MkdirTemp(u.aside(), "part-")
	if err != nil {
		return err
	}
	before, err := states(u.s.Copy)
	if err != nil {
		return err
	}
	var from []string
	for _, n := range before {
		from = append(from, filepath.Join(u.s.Copy, n))
	}
	if problem != "" {
		from = append(from, audit.File(u.s.Copy))
	}
	if err := clone(part, from...); err != nil {
		return err
	}
	at("prepared")
	if problem != "" {
		// A second name for the damaged log, and then the good one in its place at once. In between nobody
		// can find no log and begin a new one.
		if err := os.Link(log, audit.File(left)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		at("linked")
		if err := os.Rename(audit.File(part), log); err != nil {
			return err
		}
	}
	now, err := states(u.Data)
	if err != nil {
		return err
	}
	for _, n := range now {
		if err := os.Rename(filepath.Join(u.Data, n), filepath.Join(left, n)); err != nil {
			return err
		}
		at("moved")
	}
	for _, n := range before {
		if err := os.Rename(filepath.Join(part, n), filepath.Join(u.Data, n)); err != nil {
			return err
		}
		at("placed")
	}
	return nil
}

// comeBack lets the old version work again, after a bad version and after an update that did not happen.
func (u *updater) comeBack(ctx context.Context) error {
	if err := u.start(ctx); err != nil {
		return u.down(err)
	}
	at("returned")
	if !u.s.Held {
		if err := u.release(ctx); err != nil {
			return err
		}
	}
	return u.save("", "", "")
}

// down tells a person once that no version runs. The next updater tries again.
func (u *updater) down(err error) error {
	if u.s.Down {
		return err
	}
	u.s.Down = true
	return errors.Join(err, u.save(u.s.Step, "update.down", "No version of the factory runs, and a person has to look: the old one could not be brought back yet."))
}

// order gives the order to stop, unless somebody has given one already. With now it ends the jobs too.
func (u *updater) order(now bool) error {
	if control.Stopped(u.Data) != nil {
		return nil
	}
	log, err := audit.Open(audit.File(u.Data))
	if err != nil {
		return control.Stop(u.Data, me, now) // a log that a bad version damaged must not keep it at work
	}
	return control.Halt(log, u.Data, me, now)
}

// release takes the order to stop back, but never one of a person: neither one that was there before nor
// one that came later. That is only in the log, because the order file keeps the first name.
func (u *updater) release(ctx context.Context) error {
	if o := control.Stopped(u.Data); o == nil || o.By != me {
		return nil
	}
	log, err := audit.Open(audit.File(u.Data))
	if err != nil {
		return err
	}
	if who, err := u.stoppedBy(log); who != "" || err != nil {
		return err
	}
	if err := control.Release(log, u.Data, me); err != nil {
		return err
	}
	// Somebody may have stopped it in the same moment, and that order comes into the log a bit later.
	sleep(ctx, look)
	who, err := u.stoppedBy(log)
	if who != "" && control.Stopped(u.Data) == nil {
		return control.Stop(u.Data, who, false)
	}
	return err
}

// stoppedBy returns the person whose last word since the update began is a stop, or "".
func (u *updater) stoppedBy(log *audit.Log) (who string, err error) {
	recs, err := log.Records()
	for _, r := range recs {
		if r.Seq <= u.s.First || r.Actor == me {
			continue
		}
		switch r.Action {
		case "factory.stopped":
			who = r.Actor
		case "factory.started":
			who = ""
		}
	}
	return who, err
}
