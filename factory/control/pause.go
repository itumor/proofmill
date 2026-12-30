package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

const (
	firstWait   = 15 * time.Minute // from a pause to its first trial
	longestWait = 6 * time.Hour
)

// Pause is what the breaker stores when a threshold is reached. It is no order of a person: after its
// wait one job may start as a trial, and a trial that gets its request ends it.
type Pause struct {
	Since time.Time     `json:"since"`
	Why   string        `json:"why"`
	Wait  time.Duration `json:"wait"`
	Until time.Time     `json:"until"`           // when a trial may start
	Trial int           `json:"trial,omitempty"` // while one runs: one more than the last record before it
	Told  bool          `json:"told,omitempty"`  // the log has the trial already, and no job has used it up
}

func (p *Pause) Error() string {
	next := "one job may start as a trial from " + p.Until.UTC().Format("2006-01-02 15:04 UTC") + " on"
	if p.Trial != 0 {
		next = "one job runs as a trial"
	}
	return fmt.Sprintf("the breaker pauses new jobs (%s), and %s", p.Why, next)
}

func pauseFile(data string) string { return filepath.Join(data, "paused.json") }

// Paused returns the stored pause, or nil. One with broken text is still a pause, and its wait begins again.
func Paused(data string) (*Pause, error) {
	b, err := os.ReadFile(pauseFile(data))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("the pause of the breaker: %w", err)
	}
	p := &Pause{}
	if json.Unmarshal(b, p) != nil {
		p = &Pause{Why: "the stored pause cannot be read"}
	}
	p.Wait = min(max(p.Wait, firstWait), longestWait)
	return p, nil
}

// Guard asks the breaker before each job. Only the process that runs the jobs of a data folder has one.
type Guard struct {
	Breaker Breaker
	Log     *audit.Log
	Data    string
	Who     string
	Now     func() time.Time // nil: the clock

	mu    sync.Mutex
	quiet int64 // the size of a log in which no threshold is reached; time alone reaches none
}

func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// May says why no job may start: the order of a person, or a pause. It begins a pause when a threshold is
// reached. After the wait it allows a job, and does not use the trial up.
func (g *Guard) May() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, err := g.look()
	return err
}

// Enter is May for a job that starts now. Its Trial is nil when the factory is not paused.
func (g *Guard) Enter() (*Trial, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, err := g.look()
	if err != nil || p == nil {
		return nil, err
	}
	seq, _ := g.Log.Checkpoint()
	if !p.Told {
		if _, err := g.Log.Append(g.Who, "breaker.trial", "", map[string]any{"why": p.Why}); err != nil {
			return nil, err // a trial that is not in the log does not start
		}
	}
	p.Trial, p.Told = seq+1, true
	if err := replace(pauseFile(g.Data), p); err != nil {
		return nil, fmt.Errorf("the trial cannot be stored, so it does not start: %w", err)
	}
	return &Trial{guard: g, seq: seq}, nil
}

// look returns the pause whose trial may start now, or nil when there is none.
func (g *Guard) look() (*Pause, error) {
	if err := Check(g.Data); err != nil {
		return nil, err
	}
	now := g.now()
	p, err := Paused(g.Data)
	switch {
	case err != nil:
		return nil, err
	case p == nil:
		return nil, g.count(now)
	case p.Trial != 0:
		return nil, p
	case p.Until.IsZero() || p.Until.Sub(now) > p.Wait: // broken, or the clock went back
		if err := g.wait(p, now, "breaker.paused", map[string]any{}); err != nil {
			return nil, err
		}
		return nil, p
	case now.Before(p.Until):
		return nil, p
	}
	return p, nil
}

// count begins a pause when a threshold is reached.
func (g *Guard) count(now time.Time) error {
	size := int64(-1)
	if s, err := os.Stat(audit.File(g.Data)); err == nil {
		if size = s.Size(); size == g.quiet {
			return nil
		}
	}
	recs, err := g.Log.Records()
	if err != nil {
		return err
	}
	all, err := g.Breaker.Read(recs, now)
	if err != nil {
		return err
	}
	var why []string
	for _, r := range all {
		if r.Trips() {
			why = append(why, fmt.Sprintf("%s %d of %d in %d minutes", r.Threshold, r.Count, r.Limit, r.Minutes))
		}
	}
	if len(why) == 0 {
		g.quiet = size
		return nil
	}
	p := &Pause{Since: now.UTC(), Why: strings.Join(why, ", "), Wait: firstWait}
	if err := g.wait(p, now, "breaker.paused", map[string]any{}); err != nil {
		return err
	}
	return p
}

// wait stores that the wait of p begins now. The file comes before the record, because a log that cannot
// be written must not keep the factory at work.
func (g *Guard) wait(p *Pause, now time.Time, action string, detail map[string]any) error {
	p.Until, p.Trial, p.Told = now.Add(p.Wait).UTC(), 0, false
	if err := replace(pauseFile(g.Data), p); err != nil {
		return fmt.Errorf("the pause of the breaker cannot be stored: %w", err)
	}
	detail["why"], detail["wait_minutes"], detail["until"] = p.Why, int(p.Wait.Minutes()), p.Until
	if _, err := g.Log.Append(g.Who, action, "", detail); err != nil {
		return fmt.Errorf("the breaker pauses new jobs, but the log does not say so: %w", err)
	}
	return nil
}

// Recover ends the trial of a process that was killed. Call it while no job runs.
func (g *Guard) Recover() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, err := Paused(g.Data)
	if err != nil || p == nil || p.Trial == 0 {
		return err
	}
	return g.wait(p, g.now(), "breaker.trial.ended", map[string]any{"state": "killed"})
}

// Trial is the one job that runs during a pause.
type Trial struct {
	guard *Guard
	seq   int // the last record before it
}

// State finds how the job ended whose key is mine. It is empty when the log has no end of it: then nothing
// ran, such as for a ticket that was answered in an earlier round.
func (t *Trial) State(mine func(key string) bool) (key, state string, err error) {
	recs, err := t.guard.Log.Records()
	for _, r := range recs {
		if end, ok := strings.CutPrefix(r.Action, "job."); ok && r.Seq > t.seq && mine(r.Job) {
			key, state = r.Job, end
		}
	}
	return key, state, err
}

// End says how the trial ended. A request ends the pause, and a failure doubles the wait. Without a state
// no job ran, so the next one is the trial. After any other end the same wait begins again.
func (t *Trial) End(key, state string) error {
	g := t.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	p, err := Paused(g.Data)
	if err != nil || p == nil || p.Trial != t.seq+1 {
		return err // it is over already
	}
	detail := map[string]any{"job": key, "state": state}
	switch state {
	case "":
		p.Trial = 0
		return replace(pauseFile(g.Data), p)
	case "opened", "exists":
		// Breaker.Read counts from this record on, so it comes first.
		if _, err := g.Log.Append(g.Who, "breaker.ended", "", detail); err != nil {
			return err
		}
		return os.Remove(pauseFile(g.Data))
	case "failed":
		p.Wait = min(2*p.Wait, longestWait)
	}
	return g.wait(p, g.now(), "breaker.trial.ended", detail)
}
