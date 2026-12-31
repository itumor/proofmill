package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/waittest"
)

// The factory of these tests is a small program that git and go really fetch and build. It hands over to
// this test binary, which plays the version that the program says it is. So the locks and the log are the
// real ones, and no model, forge or container is needed.
const standin = `package main

import (
	"os"
	"syscall"
)

const version = %q

func main() {
	os.Setenv("STANDIN_VERSION", version)
	panic(syscall.Exec(os.Getenv("STANDIN_BIN"), os.Args, os.Environ()))
}
`

func TestMain(m *testing.M) {
	if v := os.Getenv("STANDIN_VERSION"); v != "" {
		play(v)
		return
	}
	look, minute = 20*time.Millisecond, time.Millisecond
	reserve = 64 << 20                              // the container of a job has less than 2 GB
	if dir := os.Getenv("UPDATER_DIR"); dir != "" { // an updater that is killed at one point
		at = func(point string) {
			if point == os.Getenv("UPDATER_DIES") {
				syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		}
		if err := update(context.Background(), dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	os.Setenv("STANDIN_BIN", self)
	if shared, err = os.MkdirTemp("", "proofmill-update-"); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(shared)
	os.Exit(code)
}

// play is a factory of the version v, or its trial job.
func play(v string) {
	fail := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, v, err)
			os.Exit(1)
		}
	}
	if os.Args[1] == "trial" {
		if v == "trial" {
			fail(errors.New("the trial job reached no request"))
		}
		return
	}
	if v == "dead" {
		os.Exit(1)
	}
	data := os.Args[2]
	k, err := control.Keep(data, v)
	fail(err)
	lock, err := flock(filepath.Join(data, "run.lock"))
	fail(err)
	defer lock.Close() // without a use of it, Go would close the file at some time and give the lock away
	log, err := audit.Open(audit.File(data))
	fail(err)
	write := func(name, text string) {
		file := filepath.Join(data, name)
		fail(os.MkdirAll(filepath.Dir(file), 0o700))
		fail(os.WriteFile(file, []byte(text), 0o600))
	}
	write("route-shop/state", v)
	write("format", v)
	if v != "old" {
		write("route-"+v+"/state", v)
		write("changes.yaml", "a person changed it while "+v+" ran")
	}
	working := false
	for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if control.Draining(data) != nil {
			write("route-shop/step.json", "saved by "+v)
			fail(k.Close())
			return
		}
		if stopped := control.Stopped(data) != nil; stopped == !working {
			continue
		} else if stopped { // the job that works comes to its end first
			write("work", "finished by "+v)
			working = false
		} else {
			write("work", "begun by "+v)
			working = true
			_, err := log.Append("test", "request.opened", "job-"+v, nil)
			fail(err)
		}
		next := time.Time{}
		if working && v == "hangs" {
			next = time.Now().Add(-time.Hour)
		}
		failures := 0
		if working && v == "fails" {
			failures = 3
		}
		fail(k.Say(func(w *control.Watch) { w.Working, w.Next, w.Failures = working && v != "hangs", next, failures }))
		if working && v == "breaker" {
			for i := range 5 {
				_, err := log.Append("test", "job.failed", fmt.Sprint("job-", i), nil)
				fail(err)
			}
		}
		if working && v == "vandal" {
			fail(os.WriteFile(audit.File(data), []byte("{}\n"), 0o600))
		}
	}
}

// shared holds the repo with the version "old" and its program, which every test copies.
var (
	shared string
	first  sync.Once
)

type scene struct {
	*testing.T
	dir, data, repo string
	set             settings
	checks          map[string]string // the end of the check of a commit; passed without an entry
	old, new        string            // commits
}

// started returns a factory of the version "old" that runs, and a main branch with one more commit whose
// version is next.
func started(t *testing.T, next string) *scene {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &scene{T: t, dir: filepath.Join(root, "updater"), data: filepath.Join(root, "data"), repo: filepath.Join(root, "repo"), checks: map[string]string{}}
	for _, d := range []string{s.dir, s.data, s.repo} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first.Do(func() {
		x := &scene{T: t, repo: filepath.Join(shared, "repo")}
		if err := os.Mkdir(x.repo, 0o700); err != nil {
			t.Fatal(err)
		}
		x.git("init", "-q", "-b", "main")
		x.commit("old")
		if _, err := command(t.Context(), x.repo, "go", "build", "-buildvcs=true", "-o", filepath.Join(shared, "proofmill"), "./cmd/sortie"); err != nil {
			t.Fatal(err)
		}
	})
	s.git("clone", "-q", filepath.Join(shared, "repo"), ".")
	s.old = s.git("rev-parse", "HEAD")
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sha, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/commits/"), "/")
		if strings.HasSuffix(r.URL.Path, "/status") {
			fmt.Fprint(w, `{"state":"pending","total_count":0}`)
			return
		}
		end := s.checks[sha]
		if end == "" {
			end = "success"
		}
		fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"name":"lint","status":"completed","conclusion":"success"},{"name":"test","status":"completed","conclusion":%q}]}`, end)
	}))
	t.Cleanup(forge.Close)
	program := filepath.Join(root, "bin", "proofmill")
	s.set = settings{On: true, Source: s.repo, Checks: forge.URL, MinChecks: 2, Program: program, Args: []string{"--data", s.data}, Data: s.data,
		Trial: []string{"{program}", "trial"}, WatchMinutes: 1, BusyMinutes: int(waittest.HangGuard / time.Millisecond)}
	s.save()
	u := s.updater()
	// A program that another test starts in this moment would inherit the open file, and then Linux does not run
	// it: "text file busy". So nothing starts while the file is written.
	syscall.ForkLock.RLock()
	err = errors.Join(os.Mkdir(filepath.Dir(program), 0o700), u.install(filepath.Join(shared, "proofmill")))
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := u.end(context.Background()); err != nil {
			t.Error(err)
		}
		if b, _ := os.ReadFile(filepath.Join(s.dir, "factory.log")); t.Failed() {
			t.Logf("the factories said: %s", b)
		}
	})
	s.write("leases.json", "from before")
	if err := u.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, func() error {
		if s.read("work") != "begun by old" {
			return errors.New("the old version has no job yet")
		}
		return nil
	})
	if next != "" {
		s.new = s.commit(next)
	}
	return s
}

func (s *scene) git(args ...string) string {
	s.Helper()
	out, err := command(s.Context(), s.repo, "git", append([]string{"-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false"}, args...)...)
	if err != nil {
		s.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func (s *scene) commit(version string) string {
	s.Helper()
	dir := filepath.Join(s.repo, "cmd", "sortie")
	err := errors.Join(os.MkdirAll(dir, 0o700),
		os.WriteFile(filepath.Join(s.repo, "go.mod"), []byte("module standin\n\ngo 1.26\n"), 0o600),
		os.WriteFile(filepath.Join(dir, "main.go"), fmt.Appendf(nil, standin, version), 0o600))
	if err != nil {
		s.Fatal(err)
	}
	s.git("add", ".")
	s.git("commit", "-q", "-m", version)
	return s.git("rev-parse", "HEAD")
}

func (s *scene) save() {
	b, _ := json.Marshal(s.set)
	if err := os.WriteFile(filepath.Join(s.dir, "update.json"), b, 0o600); err != nil {
		s.Fatal(err)
	}
}

func (s *scene) updater() *updater {
	s.Helper()
	u, err := load(s.dir)
	if err != nil {
		s.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(s.dir, "state.json")); err == nil {
		if err := json.Unmarshal(b, &u.s); err != nil {
			s.Fatal(err)
		}
	}
	return u
}

// process is an updater of its own, as in real life. In one process a program that another test starts would
// inherit the locks for a moment.
func (s *scene) process(dies string) *exec.Cmd {
	c := exec.CommandContext(waittest.Context(s), os.Args[0])
	c.Env = append(os.Environ(), "UPDATER_DIR="+s.dir, "UPDATER_DIES="+dies)
	return c
}

func (s *scene) update() {
	s.Helper()
	if out, err := s.process("").CombinedOutput(); err != nil {
		s.Fatalf("%v\n%s", err, out)
	}
}

// tomorrow lets the next update begin.
func (s *scene) tomorrow() {
	s.Helper()
	u := s.updater()
	u.s.Began = u.s.Began.Add(-day)
	if err := u.save("", "", ""); err != nil {
		s.Fatal(err)
	}
}

func (s *scene) write(name, text string) {
	if err := os.WriteFile(filepath.Join(s.data, name), []byte(text), 0o600); err != nil {
		s.Fatal(err)
	}
}

func (s *scene) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(s.data, name))
	return string(b)
}

// alone fails when not exactly one factory runs, or another version than want.
func (s *scene) alone(want string) {
	s.Helper()
	pids, err := s.updater().running()
	if w := control.Watching(s.data); err != nil || len(pids) != 1 || w == nil || w.By != want {
		s.Fatalf("processes %v of version %+v run, and not one of %s: %v", pids, w, want, err)
	}
}

// actions returns what the updater wrote into the log, which has to be whole.
func (s *scene) actions() (out []string) {
	s.Helper()
	recs, err := audit.Read(audit.File(s.data))
	if err != nil {
		s.Fatal(err)
	}
	for _, r := range recs {
		if r.Actor == me && strings.HasPrefix(r.Action, "update.") {
			out = append(out, r.Action)
		}
	}
	return out
}

// left returns every version of a file that was moved aside.
func (s *scene) left(name ...string) (out []string) {
	files, _ := filepath.Glob(filepath.Join(append([]string{s.updater().aside(), "left-*"}, name...)...))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		out = append(out, string(b))
	}
	return out
}

func (s *scene) logged(job string) bool {
	recs, _ := audit.Read(audit.File(s.data))
	return slices.ContainsFunc(recs, func(r audit.Record) bool { return r.Job == job })
}

// wentBack checks everything that has to be true after a bad version.
func (s *scene) wentBack(next string) {
	s.Helper()
	s.alone("old")
	if s.read("route-shop/state") != "old" || s.read("format") != "old" || s.read("leases.json") != "from before" {
		s.Error("the data from before is not back")
	}
	if _, err := os.Stat(filepath.Join(s.data, "route-"+next)); err == nil {
		s.Error("the old version sees what the new one left")
	}
	if u := s.updater(); !slices.Equal(u.s.Bad, []string{s.new}) || u.s.Step != "" {
		s.Errorf("the memory is %+v", u.s)
	}
	if !s.logged("job-old") {
		s.Error("a record from before is lost")
	}
	if control.Stopped(s.data) != nil {
		return // a person has to look first
	}
	was := len(s.actions())
	s.tomorrow()
	s.update()
	if got := s.actions(); len(got) != was {
		s.Error("the bad version was tried again:", got)
	}
	s.alone("old")
}

func TestAnUpdateStays(t *testing.T) {
	t.Parallel()
	s := started(t, "good")
	s.update()
	s.alone("good")
	if got := s.actions(); !slices.Equal(got, []string{"update.began", "update.stays"}) {
		t.Error(got)
	}
	if is, err := revision(s.set.Program); is != s.new {
		t.Error("the program in place is of", is, err)
	}
	u := s.updater()
	if b, err := os.ReadFile(filepath.Join(u.s.Copy, "work")); string(b) != "finished by old" {
		t.Errorf("the job of the old version was not at its end before the copy: %q %v", b, err)
	}
	if is, err := revision(filepath.Join(u.s.Folder, "old")); is != s.old {
		t.Error("the kept program is of", is, err)
	}
	if control.Stopped(s.data) != nil {
		t.Error("the factory is still stopped")
	}
	// One a day, however many versions there are.
	s.commit("good2")
	s.update()
	s.alone("good")
	s.tomorrow()
	s.update()
	s.alone("good2")
}

func TestABadVersionIsTakenBack(t *testing.T) {
	t.Parallel()
	for next, why := range map[string]string{
		"dead":    "ended at once",
		"hangs":   "no sign of life",
		"breaker": "the breaker tripped",
		"trial":   "the trial job failed",
		"fails":   "its rounds fail",
	} {
		t.Run(next, func(t *testing.T) {
			t.Parallel()
			s := started(t, next)
			if next != "trial" && next != "fails" { // the reason has to come before the end of the watch
				s.set.WatchMinutes = int(waittest.HangGuard / time.Millisecond)
				s.save()
			}
			s.update()
			if got := s.actions(); !slices.Equal(got, []string{"update.began", "update.failed", "update.went_back"}) {
				t.Error(got)
			}
			recs, _ := audit.Read(audit.File(s.data))
			if !slices.ContainsFunc(recs, func(r audit.Record) bool {
				return r.Action == "update.failed" && strings.Contains(string(r.Detail), why)
			}) {
				t.Errorf("the log does not name the reason %q", why)
			}
			if next != "dead" {
				if !s.logged("job-" + next) {
					t.Error("a record of the new version is lost")
				}
				if !slices.Contains(s.left("route-"+next, "state"), next) {
					t.Error("what the new version left is lost")
				}
				if s.read("changes.yaml") == "" {
					t.Error("a setting that a person changed in the meantime is lost")
				}
			}
			if control.Stopped(s.data) != nil {
				t.Error("the factory is still stopped")
			}
			s.wentBack(next)
		})
	}
}

// A version that destroys the log: the one from before counts, the other is kept, and nothing starts. That
// has to be so wherever the updater is killed.
func TestADamagedLogKeepsTheFactoryStopped(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"", "prepared", "linked", "moved", "placed", "restored"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			s := started(t, "vandal")
			s.set.WatchMinutes = int(waittest.HangGuard / time.Millisecond)
			s.save()
			if point != "" {
				s.dies(point)
			}
			s.update()
			s.wentBack("vandal")
			if got := s.actions(); !slices.Equal(got, []string{"update.began", "update.failed", "update.went_back"}) {
				t.Error(got)
			}
			if !slices.Contains(s.left("audit.jsonl"), "{}\n") {
				t.Errorf("the damaged log is not kept: %q", s.left("audit.jsonl"))
			}
			if control.Stopped(s.data) == nil {
				t.Error("the factory works, although its last records count for no limit")
			}
		})
	}
}

func TestAVersionIsNotTaken(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(s *scene){
		"off":               func(s *scene) { s.set.On = false },
		"a red check":       func(s *scene) { s.checks[s.new] = "failure" },
		"a canceled check":  func(s *scene) { s.checks[s.new] = "cancelled" },
		"too few checks":    func(s *scene) { s.set.MinChecks = 3 },
		"on another branch": func(s *scene) { s.git("branch", "other"); s.git("reset", "-q", "--hard", s.old) },
		"stopped by a person": func(s *scene) {
			if err := control.Stop(s.data, "somebody", false); err != nil {
				s.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := started(t, "good")
			change(s)
			s.save()
			s.update()
			s.alone("old")
			if got := s.actions(); len(got) > 0 {
				t.Error(got)
			}
		})
	}
}

// The newest green commit counts, and a newer red one does not hide it.
func TestARedCommitDoesNotHideAGreenOne(t *testing.T) {
	t.Parallel()
	s := started(t, "good")
	s.checks[s.commit("dead")] = "failure"
	s.update()
	s.alone("good")
}

func TestGreen(t *testing.T) {
	t.Parallel()
	run := func(status, end string) string {
		return fmt.Sprintf(`{"total_count":1,"check_runs":[{"name":"test","status":%q,"conclusion":%q}]}`, status, end)
	}
	const none = `{"state":"pending","total_count":0}`
	for name, c := range map[string]struct {
		runs, status string
		want         bool
	}{
		"passed":              {run("completed", "success"), none, true},
		"still runs":          {run("in_progress", ""), none, false},
		"timed out":           {run("completed", "timed_out"), none, false},
		"only skipped":        {run("completed", "skipped"), none, false},
		"no checks":           {`{"total_count":0,"check_runs":[]}`, none, false},
		"not all can be read": {`{"total_count":2,"check_runs":[]}`, none, false},
		"old kind failed":     {run("completed", "success"), `{"state":"failure","total_count":1}`, false},
		"old kind passed":     {`{"total_count":0,"check_runs":[]}`, `{"state":"success","total_count":1}`, true},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/status") {
				fmt.Fprint(w, c.status)
			} else {
				fmt.Fprint(w, c.runs)
			}
		}))
		if why, err := green(waittest.Context(t), s.URL, 1); err != nil || (why == "") != c.want {
			t.Errorf("%s: %q, %v", name, why, err)
		}
		s.Close()
	}
}

func (s *scene) person(do func(*audit.Log, string, string) error) {
	s.Helper()
	log, err := audit.Open(audit.File(s.data))
	if err == nil {
		err = do(log, s.data, "somebody")
	}
	if err != nil {
		s.Fatal(err)
	}
}

func halt(log *audit.Log, data, who string) error { return control.Halt(log, data, who, false) }

// A person who stops the factory during the update has the last word. The new version proves nothing while it
// stands still, so the watch only ends after the person starts it.
func TestAStopOfAPersonStays(t *testing.T) {
	t.Parallel()
	s := started(t, "good")
	s.dies("ordered")
	s.person(halt)
	over := make(chan error, 1)
	go func() { over <- s.process("").Run() }()
	waittest.Until(t, func() error { // the trial has passed, so only the stop keeps the watch open
		if b, _ := os.ReadFile(filepath.Join(s.dir, "state.json")); !strings.Contains(string(b), `"tried": true`) {
			return errors.New("the trial has not passed yet")
		}
		return nil
	})
	waittest.Never(t, over, 200*time.Millisecond, "the end of the watch of a stopped factory")
	if control.Stopped(s.data) == nil {
		t.Error("the updater took the order of a person back")
	}
	s.person(control.Release)
	if err := waittest.Receive(t, over, "the end of the watch"); err != nil {
		t.Fatal(err)
	}
	s.alone("good")
}

// A person who drains the new version during its watch wants it to end. That says nothing against the version, and
// what the drain saved stays where the next run looks for it.
func TestADrainOfAPersonIsNoFault(t *testing.T) {
	t.Parallel()
	drain := func(s *scene) {
		s.Helper()
		s.person(func(log *audit.Log, data, who string) error {
			_, err := control.DrainKeeper(log, data, who, time.Hour)
			return err
		})
	}
	goesOn := func(s *scene) {
		s.Helper()
		if s.read("route-shop/step.json") != "saved by good" {
			s.Fatal("what the drain saved is gone")
		}
		if pids, err := s.updater().running(); err != nil || len(pids) != 0 {
			s.Fatalf("processes %v run after the drain: %v", pids, err)
		}
		if err := s.updater().start(waittest.Context(s)); err != nil {
			s.Fatal(err)
		}
		s.update()
		s.alone("good")
		if got := s.actions(); !slices.Equal(got, []string{"update.began", "update.stays"}) {
			s.Errorf("the log says %q", got)
		}
	}
	t.Run("between two updaters", func(t *testing.T) {
		t.Parallel()
		s := started(t, "good")
		s.dies("released")
		drain(s)
		waittest.Until(t, func() error {
			if pids, err := s.updater().running(); err != nil || len(pids) > 0 {
				return fmt.Errorf("processes %v still run: %v", pids, err)
			}
			return nil
		})
		s.update()
		goesOn(s)
	})
	t.Run("while one watches", func(t *testing.T) {
		t.Parallel()
		s := started(t, "good")
		s.dies("ordered")
		s.person(halt) // keeps the watch open
		over := make(chan error, 1)
		go func() { over <- s.process("").Run() }()
		waittest.Until(t, func() error {
			if b, _ := os.ReadFile(filepath.Join(s.dir, "state.json")); !strings.Contains(string(b), `"tried": true`) {
				return errors.New("the trial has not passed yet")
			}
			return nil
		})
		drain(s)
		if err := waittest.Receive(t, over, "the end of the updater"); err != nil {
			t.Fatal(err)
		}
		s.person(control.Release)
		goesOn(s)
	})
}

// A stop that the same person took back again is no reason to stay stopped.
func TestAStopThatIsOverDoesNotCount(t *testing.T) {
	t.Parallel()
	s := started(t, "good")
	s.dies("built")
	s.person(halt)
	s.person(control.Release)
	u := s.updater()
	if err := errors.Join(u.save("stop", "", ""), u.order(false)); err != nil {
		t.Fatal(err)
	}
	s.update()
	s.alone("good")
	if control.Stopped(s.data) != nil {
		t.Error("the factory is still stopped")
	}
}

// A person who starts the factory after a crash of the updater gets a factory that works, and no job of it is lost.
func TestAStartOfAPersonAfterACrashCounts(t *testing.T) {
	t.Parallel()
	for point, want := range map[string]string{"stopped": "old", "swapped": "good"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			s := started(t, "good")
			s.dies(point)
			s.person(control.Release)
			if err := s.updater().start(waittest.Context(t)); err != nil {
				t.Fatal(err)
			}
			pids, _ := s.updater().running()
			s.update()
			s.alone(want)
			if now, _ := s.updater().running(); !slices.Equal(now, pids) {
				t.Errorf("the factory of the person was ended: %v and now %v", pids, now)
			}
		})
	}
}

// A factory that dies is gone from the list of processes before it gives its lock back. The updater has to wait
// for the lock then, or it would leave no version running.
func TestTheLockOfADyingFactoryIsWaitedFor(t *testing.T) {
	t.Parallel()
	u := &updater{settings: settings{Data: t.TempDir()}}
	dying, err := flock(filepath.Join(u.Data, "run.lock"))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		lock, err := u.hold(waittest.Context(t))
		if err == nil {
			lock.Close()
		}
		got <- err
	}()
	waittest.Never(t, got, 100*time.Millisecond, "an answer while the lock is held")
	dying.Close()
	if err := waittest.Receive(t, got, "the lock"); err != nil {
		t.Error(err)
	}
}

func TestJobsThatDoNotEndPutTheUpdateOff(t *testing.T) {
	t.Parallel()
	s := started(t, "good")
	u := s.updater()
	u.BusyMinutes = 0 // the time is over at once
	u.s = memory{Old: s.old, New: s.new, Began: time.Now().UTC(), Folder: s.dir}
	// The job works on, because this factory does not see the order.
	pids, err := u.running()
	if err != nil || len(pids) != 1 {
		t.Fatal(pids, err)
	}
	syscall.Kill(pids[0], syscall.SIGSTOP)
	// Between two rounds the file says that no job works. So the test says it, and not the moment of the pause.
	real := s.read("watch.json")
	s.write("watch.json", fmt.Sprintf(`{"pid":%d,"working":true}`, pids[0]))
	err = u.stop(waittest.Context(t))
	s.write("watch.json", real)
	syscall.Kill(pids[0], syscall.SIGCONT)
	if err != nil || u.s.Step != "return" {
		t.Fatal(u.s.Step, err)
	}
	s.update()
	s.alone("old")
	if got := s.actions(); !slices.Equal(got, []string{"update.put_off"}) || control.Stopped(s.data) != nil {
		t.Error(got, control.Stopped(s.data))
	}
}

// dies runs an updater that is killed at a point, and fails when it never gets there.
func (s *scene) dies(point string) {
	s.Helper()
	out, err := s.process(point).CombinedOutput()
	if e := (*exec.ExitError)(nil); !errors.As(err, &e) || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		s.Fatalf("the updater did not get to %q: %v\n%s", point, err, out)
	}
	if pids, err := s.updater().running(); err != nil || len(pids) > 1 {
		s.Fatalf("after the crash at %q the processes %v run: %v", point, pids, err)
	}
}

func TestAKilledUpdaterGoesOn(t *testing.T) {
	t.Parallel()
	for next, points := range map[string][]string{
		"good":  {"built", "ordered", "ended", "copied", "swapped", "started", "released", "watched"},
		"trial": {"prepared", "moved", "placed", "restored", "returned"},
	} {
		for _, point := range points {
			t.Run(point, func(t *testing.T) {
				t.Parallel()
				s := started(t, next)
				s.dies(point)
				if point == "built" { // nothing had begun, and the day counts
					s.update()
					s.alone("old")
					return
				}
				s.update()
				if next == "good" {
					s.alone("good")
				} else {
					s.wentBack(next)
				}
				if control.Stopped(s.data) != nil {
					t.Error("the factory is still stopped")
				}
			})
		}
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"an unknown word":  `{"onn": true}`,
		"no trial":         `{"source":"a","checks":"b","min_checks":1,"program":"/p","data":"/d","args":["/d"]}`,
		"another folder":   `{"source":"a","checks":"b","min_checks":1,"trial":["t"],"program":"/p","data":"/d","args":["--data","/e"]}`,
		"a relative path":  `{"source":"a","checks":"b","min_checks":1,"trial":["t"],"program":"p","data":"/d","args":["/d"]}`,
		"no min_checks":    `{"source":"a","checks":"b","trial":["t"],"program":"/p","data":"/d","args":["/d"]}`,
		"no time to watch": `{"source":"a","checks":"b","min_checks":1,"trial":["t"],"program":"/p","data":"/d","args":["/d"],"watch_minutes":0}`,
		"data around it":   `{"source":"a","checks":"b","min_checks":1,"trial":["t"],"program":"/p","data":"/","args":["/"]}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "update.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := load(dir); err == nil {
			t.Error(name, "is accepted")
		}
	}
}

// The example of the guide has to be right, and off.
func TestTheGuide(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "factory", "guides", "self-update.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(page), "```json\n")
	text, _, _ = strings.Cut(text, "```")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "update.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if u, err := load(dir); err != nil || u.On || u.WatchMinutes != 30 {
		t.Errorf("%+v, %v", u, err)
	}
}

// A panel that looks at the lock must not make the file of a killed factory look like a sign of life.
func TestAnOldFileIsNoSignOfLife(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	gone := exec.CommandContext(t.Context(), "true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(control.Watch{PID: gone.Process.Pid, Working: true})
	if err := os.WriteFile(filepath.Join(data, "watch.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	panel, err := flock(filepath.Join(data, "watch.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer panel.Close()
	if control.Watching(data) == nil {
		t.Fatal("this test proves nothing any more")
	}
	if alive(data) || !quiet(data) {
		t.Error("a killed factory looks alive")
	}
}

// Every step of an update asks which factories run, also on a system with a small ps.
func TestProcessesShowsTheWholeCommandLine(t *testing.T) {
	t.Parallel()
	c := exec.Command("sh", "-c", "read x; exit 0", "a name", "--data", "a b")
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	defer in.Close()
	want := "sh -c read x; exit 0 a name --data a b"
	all, err := processes()
	if got := all[c.Process.Pid]; err != nil || !strings.HasSuffix(got, want) {
		t.Errorf("%q, want %q, %v", got, want, err)
	}
}
