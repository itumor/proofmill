package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/waittest"
)

// lives runs the command as a health check does, in a folder without a factory.yaml.
func lives(t *testing.T, data string) error {
	t.Helper()
	return run(t.Context(), []string{"--config", filepath.Join(t.TempDir(), "none.yaml"), "--data", data, "alive"}, nil)
}

// often lets each loop store its sign at every turn, so that no test waits for a minute.
func often(t *testing.T) {
	t.Helper()
	old := signEvery
	signEvery = 0
	t.Cleanup(func() { signEvery = old })
}

// signed stores a sign of life that is so old, as a run before this one left it.
func signed(t *testing.T, data string, age time.Duration) {
	t.Helper()
	b, err := json.Marshal(control.Watch{Sign: time.Now().Add(-age).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(data, "sign.part")
	if err := errors.Join(os.WriteFile(part, b, 0o600), os.Rename(part, filepath.Join(data, "watch.json"))); err != nil {
		t.Fatal(err)
	}
}

// signOf reads the stored sign of life. It is zero without one.
func signOf(t *testing.T, data string) time.Time {
	t.Helper()
	var w control.Watch
	b, err := os.ReadFile(filepath.Join(data, "watch.json"))
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}
	}
	if err := errors.Join(err, json.Unmarshal(b, &w)); err != nil {
		t.Fatal(err)
	}
	return w.Sign
}

// renewed makes the sign old and waits until the factory gives a new one.
func renewed(t *testing.T, data string) {
	t.Helper()
	signed(t, data, time.Hour)
	waittest.Until(t, func() error { return lives(t, data) })
}

func eachWay(t *testing.T, test func(t *testing.T, watch bool)) {
	for name, watch := range map[string]bool{"a single run": false, "with --watch": true} {
		t.Run(name, func(t *testing.T) { test(t, watch) })
	}
}

func TestAliveWhileItWorks(t *testing.T) {
	often(t)
	eachWay(t, func(t *testing.T, watch bool) {
		d := newDesk(t, works)
		d.ticket("tickets", "A")
		d.begin(watch)
		d.starts("A", "first")
		renewed(t, d.data)
	})
}

func TestAliveWhileEveryPlaceIsTaken(t *testing.T) {
	often(t)
	eachWay(t, func(t *testing.T, watch bool) {
		d := newDesk(t, works+"limits: { parallel: 1 }\n")
		d.ticket("tickets", "A")
		d.begin(watch)
		d.starts("A", "first")
		d.ticket("tickets", "B")
		renewed(t, d.data)
		d.nothing("while the only place is taken")
	})
}

// Between two rounds the factory waits, after a good one and after a failed one.
func TestAliveWhileItWaits(t *testing.T) {
	often(t)
	for name, code := range map[string]int{"for tickets": 0, "after a failure": 1} {
		t.Run(name, func(t *testing.T) {
			x := watched(t)
			x.end()
			most = time.Hour
			c, err := x.load()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			over := make(chan error, 1)
			engine := func(context.Context, []string, io.Writer, io.Writer) int { return code }
			go func() {
				over <- keep(ctx, c, x.load, x.data, audit.File(x.data), "test", "operator", engine, time.Hour)
			}()
			defer func() {
				cancel()
				waittest.Receive(t, over, "the end of the factory")
			}()
			waittest.Until(t, func() error {
				if w := control.Watching(x.data); w == nil || w.Working || w.Next.IsZero() || w.Failures != code {
					return errors.New("the round has not ended")
				}
				return nil
			})
			renewed(t, x.data)
		})
	}
}

func TestAliveWhenAPersonStoppedIt(t *testing.T) {
	often(t)
	x := watched(t)
	x.turn("a round")
	if err := control.Halt(x.log(), x.data, "otto", true); err != nil {
		t.Fatal(err)
	}
	if err := lives(t, x.data); err != nil {
		t.Error("the process still runs:", err)
	}
	// The sign goes on, so that the factory is alive right after the start too.
	signed(t, x.data, time.Hour)
	waittest.Until(t, func() error {
		if time.Since(signOf(t, x.data)) > time.Minute {
			return errors.New("no new sign while the factory is stopped")
		}
		return nil
	})
	if err := x.end(); err != nil {
		t.Fatal(err)
	}
	if err := lives(t, x.data); err != nil {
		t.Error("no process runs:", err)
	}
	signed(t, x.data, time.Hour)
	if err := lives(t, x.data); err != nil {
		t.Error("with an old sign:", err)
	}
	if err := control.Release(x.log(), x.data, "otto"); err != nil {
		t.Fatal(err)
	}
	if lives(t, x.data) == nil {
		t.Error("control: the old sign counts after the start")
	}
}

func TestAliveAfterASingleRun(t *testing.T) {
	d := newDesk(t, works)
	signed(t, d.data, time.Hour)
	if err := waittest.Receive(t, d.begin(false), "the end of a run without tickets"); err != nil {
		t.Fatal(err)
	}
	if err := lives(t, d.data); err != nil {
		t.Error(err)
	}
	if w := control.Watching(d.data); w != nil {
		t.Errorf("a run that ended keeps the factory running: %+v", w)
	}
}

func TestAliveWhileTheBreakerPauses(t *testing.T) {
	d := newDesk(t, works+trips)
	d.fails()
	d.ticket("tickets", "A")
	signed(t, d.data, time.Hour)
	p := (*control.Pause)(nil)
	if err := waittest.Receive(t, d.begin(false), "the end of the run"); !errors.As(err, &p) {
		t.Fatal("control: the breaker does not pause:", err)
	}
	if err := lives(t, d.data); err != nil {
		t.Error(err)
	}
}

func TestAliveRefusesRunsThatCannotStart(t *testing.T) {
	often(t)
	for _, tt := range []struct {
		name, want string
		spoil      func(data string) error
	}{
		{"the data folder is refused", "a newer release", func(data string) error { return os.WriteFile(filepath.Join(data, "format"), []byte("99\n"), 0o600) }},
		{"the log does not open", "", func(data string) error { return os.Mkdir(audit.File(data), 0o700) }},
		{"the orchestrator does not start", "the orchestrator could not start", func(string) error { return nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, data := configured(t, sound), t.TempDir()
			if err := tt.spoil(data); err != nil {
				t.Fatal(err)
			}
			engine := func(context.Context, []string, io.Writer, io.Writer) int { return 1 }
			fails := func() {
				t.Helper()
				for range 2 {
					if err := run(t.Context(), []string{"--config", file, "--data", data, "run"}, engine); err == nil || !strings.Contains(err.Error(), tt.want) {
						t.Fatal("control: the run does not fail:", err)
					}
				}
			}
			fails()
			if err := lives(t, data); err == nil || !signOf(t, data).IsZero() {
				t.Error("it gave a sign of life:", err)
			}
			signed(t, data, time.Hour)
			old := signOf(t, data)
			fails()
			if err := lives(t, data); err == nil || !signOf(t, data).Equal(old) {
				t.Error("it renewed the old sign:", err)
			}
		})
	}
}

func TestAliveRefusesAnOldSign(t *testing.T) {
	data := t.TempDir()
	signed(t, data, 9*time.Minute)
	if err := lives(t, data); err != nil {
		t.Error("control:", err)
	}
	signed(t, data, 11*time.Minute)
	if err := lives(t, data); err == nil || !strings.Contains(err.Error(), "11m0s ago") {
		t.Error("the reason does not say how old the sign is:", err)
	}
	if code := Main(t.Context(), []string{"alive", "--data", data}, nil); code != 1 {
		t.Error("exit code", code)
	}
	if list, err := os.ReadDir(data); err != nil || len(list) != 1 {
		t.Errorf("the command wrote something: %v %v", list, err)
	}
}

func TestAliveRefusesAMissingRun(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	if err := lives(t, data); err == nil || !strings.Contains(err.Error(), "no run gave a sign of life") {
		t.Error("no data folder:", err)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Error("the command made the data folder:", err)
	}
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if code := Main(t.Context(), []string{"--data", data, "alive"}, nil); code != 1 {
		t.Error("an empty data folder: exit code", code)
	}
}

// After the end of the orchestrator a run can wait for a job beside the tickets, and that takes as long as a ticket.
// The wait gives signs while the job writes to the log, and not for ever when it hangs.
func TestTheWaitForOtherJobsGivesSigns(t *testing.T) {
	const quiet = time.Hour
	for _, tt := range []struct {
		name, actor, job string // of the records that come every half hour
		started, alive   bool   // after three hours
	}{
		{"the job works", "otto", "A", true, true},
		{"the orchestrator did not start", "otto", "A", false, false},
		{"the job hangs", "", "", true, false},
		{"only the panel writes", "panel", "A", true, false},
		{"only the settings change", "otto", "", true, false},
		{"only a lesson is tested", "otto", "learn:A", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := t.TempDir()
			log, err := audit.Open(audit.File(data))
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				ctx := signing(t.Context(), func() error { return control.Sign(data) })
				done, over := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(over)
					await(ctx, done, tt.started, quiet, moves(log, "otto"))
				}()
				for i := range 6 {
					time.Sleep(quiet / 2)
					synctest.Wait()
					if _, err := control.Alive(data); i == 0 && (err == nil) != tt.started {
						t.Error("after half an hour:", err)
					}
					if tt.actor != "" {
						if _, err := log.Append(tt.actor, "round", tt.job, nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				if _, err := control.Alive(data); (err == nil) != tt.alive {
					t.Error("after three hours:", err)
				}
				close(done)
				<-over
			})
		})
	}
}

func TestMovesWithoutAudit(t *testing.T) {
	log := audit.Discard()
	moved := moves(log, "otto")
	if moved() {
		t.Error("nothing was written")
	}
	if _, err := log.Append("otto", "round", "A", nil); err != nil {
		t.Fatal(err)
	}
	if !moved() || moved() {
		t.Error("one record is not one move")
	}
}

// The wait must not give up on a job that only uses the time that the settings allow.
func TestLongestQuietKeepsToTheLimits(t *testing.T) {
	for minutes, want := range map[float64]time.Duration{10: 2 * time.Hour, 480: 16 * time.Hour} {
		for _, name := range []string{"worker_minutes", "check_minutes"} {
			if got := longestQuiet(&config.Config{Limits: config.Limits{name: minutes}}); got != want {
				t.Errorf("%s %v: %s, want %s", name, minutes, got, want)
			}
		}
	}
}

func TestSignsKeepTheirDistance(t *testing.T) {
	n := 0
	ctx := signing(t.Context(), func() error { n++; return errors.New("the disk is full") })
	for range 5 {
		sign(ctx)
	}
	if n != 1 {
		t.Error(n, "signs in a moment, want 1 also when it cannot be stored")
	}
	sign(t.Context()) // a round of nobody
}
