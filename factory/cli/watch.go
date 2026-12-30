package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/domain"
)

// errSwitched ends the turn of a route whose switches changed. The next turn begins with the new ones.
var errSwitched = errors.New("the switches of the project changed")

// gate stands before the router and asks directly before each job whether it may start.
type gate struct {
	*router.Router
	may func() error
	// places is how many jobs may work at the same time. The orchestrator keeps to it for the tickets, but
	// it does not know of the jobs that solve a conflict or repair an update.
	places func() int
	// breaker pauses the factory and allows a trial. Nil: it is off.
	breaker *control.Guard

	mu      sync.Mutex
	active  []string // the tickets of the jobs that started and did not end; empty for a job beside them
	trial   *trial   // the only job that may start during a pause, while it runs
	working int
	resting int   // jobs that wait for a forge or for the files of another job, and so work on nothing
	waking  int   // those of them that want to go on, before any new job
	over    error // no job starts any more
}

// trial is the job that tries whether the factory can go on.
type trial struct {
	*control.Trial
	ticket string   // as the tracker calls it; empty for a job beside the tickets
	others []string // the tickets of the jobs from before the pause, which may end during the trial
}

// mine reports whether a job with this key in the log is the trial. The key of a ticket is what the tracker
// calls it, often with the project in front. Beside the tickets, only one job runs at a time.
func (t *trial) mine(key string) bool {
	is := func(ticket string) bool {
		return ticket != "" && (key == ticket || strings.HasSuffix(key, "-"+ticket) && !strings.HasPrefix(key, "bot_"))
	}
	if t.ticket == "" {
		return !slices.ContainsFunc(t.others, is)
	}
	return is(t.ticket) && !slices.Contains(t.others, key)
}

// Do runs one job. When it may not start, it waits for the end of the turn, which comes when the last
// running job has ended.
func (g *gate) Do(ctx context.Context, issue domain.Issue) (domain.TokenUsage, error) {
	if !g.enterFor(ctx, issue.Identifier) {
		<-ctx.Done()
		return domain.TokenUsage{}, ctx.Err()
	}
	defer g.leaveFor(ctx, issue.Identifier)
	return g.Router.Do(ctx, issue)
}

func (g *gate) leave() { g.leaveFor(context.Background(), "") }

// leaveFor ends the job of a ticket. ctx is the one it ran with.
func (g *gate) leaveFor(ctx context.Context, ticket string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.working--
	if i := slices.Index(g.active, ticket); i >= 0 {
		g.active = slices.Delete(g.active, i, i+1)
	}
	t := g.trial
	if t == nil || t.ticket != ticket {
		return
	}
	g.trial = nil
	key, state, err := t.State(t.mine)
	drained := g.Router != nil && g.Drain != nil && g.Drain() != nil
	if state == "failed" && ctx.Err() != nil || state == "waiting" && drained || err != nil {
		state = "cancelled" // somebody ended it, or nobody knows, so it says nothing about the factory
	}
	if err := errors.Join(err, t.End(key, state)); err != nil {
		fmt.Fprintln(os.Stderr, "the end of the trial:", err)
	}
}

// enter waits for a free place. It says no when no job may start any more.
func (g *gate) enter(ctx context.Context) bool { return g.enterFor(ctx, "") }

func (g *gate) enterFor(ctx context.Context, ticket string) bool {
	for {
		if in, over := g.tryFor(ticket); in || over {
			return in
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(glance):
		}
	}
}

func (g *gate) try() (in, over bool) { return g.tryFor("") }

func (g *gate) tryFor(ticket string) (in, over bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.over == nil {
		why := g.may()
		if p := (*control.Pause)(nil); g.trial != nil && errors.As(why, &p) {
			return false, false // the end of the trial decides
		}
		g.over = why
	}
	if g.over != nil {
		return false, true
	}
	if g.places != nil && g.working+g.waking >= g.places() {
		return false, false
	}
	if g.breaker != nil {
		t, err := g.breaker.Enter()
		if err != nil {
			g.over = err
			return false, true
		}
		if t != nil {
			g.trial = &trial{Trial: t, ticket: ticket, others: slices.Clone(g.active)}
		}
	}
	g.active = append(g.active, ticket)
	g.working++
	return true, false
}

// rest gives the place of a job to another one while it only waits. back waits until it has a place again.
// When ctx ends first, the job counts as working too, because it comes to its end now.
func (g *gate) rest() (back func(ctx context.Context) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.working--
	g.resting++
	return func(ctx context.Context) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.waking++
		for ctx.Err() == nil && g.places != nil && g.working >= g.places() {
			g.mu.Unlock()
			sleep(ctx, glance)
			g.mu.Lock()
		}
		g.waking--
		g.resting--
		g.working++
		return ctx.Err()
	}
}

// extra is how many more jobs than places the orchestrator may start, because others rest. It is never more
// than the places, so that jobs do not pile up behind a slow forge.
func (g *gate) extra() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return min(g.resting, g.places())
}

func (g *gate) shut(why error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if o := (*control.Order)(nil); !errors.As(g.over, &o) {
		g.over = why
	}
}

func (g *gate) closed() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.over
}

// empty reports whether no job runs and none will.
func (g *gate) empty() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.over != nil && g.working == 0 && g.resting == 0
}

// idle reports whether every job that runs only waits.
func (g *gate) idle() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.working == 0
}

// failedSince reports whether a job failed after record n. A ticket that failed for good is told in
// every round and is no new failure.
func failedSince(log *audit.Log, n int) bool {
	recs, err := log.Records()
	return err != nil || slices.ContainsFunc(recs, func(r audit.Record) bool {
		return r.Seq > n && (r.Action == "job.failed" || r.Action == "job.refused")
	})
}

var (
	glance = time.Second      // how soon a stop reaches a run
	most   = 15 * time.Minute // the longest pause after failures
	mercy  = 10 * time.Second // what a step at the time limit of a drain has to end in
)

// pause is the time to the next round. It doubles with each failure in a row.
func pause(every time.Duration, failures int) time.Duration {
	for range failures {
		if every *= 2; every >= most {
			break
		}
	}
	return every
}

// keep does one round after the other until ctx ends or somebody drains it. Nothing that goes wrong in a
// round ends it.
func keep(ctx context.Context, c *config.Config, load func() (*config.Config, error), data, logFile, who, role string, engine Engine, every time.Duration) error {
	if every <= 0 {
		return errors.New("--every must be positive")
	}
	if !c.Feature("audit").On || !c.Feature("gates").On {
		return errors.New("run --watch needs the features gates and audit")
	}
	k, err := control.Keep(data, who)
	if err != nil {
		return err
	}
	defer k.Close()
	now, free, err := begin(c, load, data, logFile, who)
	if err != nil {
		return err
	}
	defer free()
	now.every = every
	say := func(change func(w *control.Watch)) {
		if err := k.Say(change); err != nil {
			fmt.Fprintln(os.Stderr, "the panel cannot see what this process does:", err)
		}
	}
	fmt.Fprintln(os.Stderr, "the factory keeps running")
	paused := "" // what was told about the pause of the breaker
	for failures, told := 0, false; ctx.Err() == nil; {
		if d := control.Draining(data); d != nil {
			fmt.Fprintf(os.Stderr, "the run ends, because %s asked for it; the next one needs no start\n", d.By)
			return nil
		}
		if o := control.Stopped(data); o != nil {
			if !told {
				fmt.Fprintln(os.Stderr, o)
				say(func(w *control.Watch) { w.Working, w.Next, w.Failures, w.Problem = false, time.Time{}, 0, "" })
			}
			failures, told = 0, true
			sleep(ctx, glance)
			continue
		}
		told = false
		say(func(w *control.Watch) { w.Working, w.Next = true, time.Time{} })
		err, left := bounded(ctx, data, func(ctx context.Context) error { return turn(ctx, now, data, role, engine) })
		if left {
			fmt.Fprintln(os.Stderr, "the time limit of the drain is over, and a step does not end, so the run leaves it behind")
			return nil
		}
		if control.Draining(data) != nil {
			continue
		}
		if o := (*control.Order)(nil); ctx.Err() != nil || control.Stopped(data) != nil || errors.As(err, &o) {
			continue // a stop is no failure, also when somebody has taken it back already
		}
		problem := ""
		if failures++; err == nil {
			failures, paused = 0, ""
		} else if p := (*control.Pause)(nil); errors.As(err, &p) { // the trial must not wait longer than the breaker says
			if failures, problem = 0, err.Error(); problem != paused {
				fmt.Fprintln(os.Stderr, problem)
			}
			paused = problem
		} else if problem = err.Error(); !errors.Is(err, errSpent) {
			fmt.Fprintln(os.Stderr, "round:", problem)
		}
		next := time.Now().Add(pause(every, failures))
		say(func(w *control.Watch) {
			w.Working, w.Next, w.Failures, w.Problem = false, next.UTC(), failures, strings.ToValidUTF8(router.Visible(problem), "")
		})
		for ctx.Err() == nil && control.Stopped(data) == nil && control.Draining(data) == nil && time.Now().Before(next) {
			sleep(ctx, min(glance, time.Until(next)))
		}
	}
	return nil // whoever ends it wanted that
}

// bounded does work until the time limit of a drain. Shortly before it, the context of work ends. left says
// that work goes on all the same, and nobody waits for it.
func bounded(ctx context.Context, data string, work func(context.Context) error) (err error, left bool) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	done := make(chan error, 1)
	go func() { done <- work(ctx) }()
	for told := false; ; {
		select {
		case err := <-done:
			return err, false
		case <-time.After(glance):
		}
		d := control.Draining(data)
		if d == nil {
			continue
		}
		switch rest := time.Until(d.Until); {
		case rest <= 0 && told: // a short limit can be over at the first look, and the jobs still have to store their work
			return nil, true
		case rest <= min(mercy, d.Until.Sub(d.At)/4):
			end()
			told = true
		}
	}
}

var errSpent = errors.New("the money for today is used up, so no job starts before midnight UTC")

// turn is one round with the newest settings.
func turn(ctx context.Context, now *running, data, role string, engine Engine) (err error) {
	defer func() { // one ticket that nobody thought of must not end the factory
		if p := recover(); p != nil {
			err = fmt.Errorf("the round broke off: %v", p)
		}
	}()
	c := now.round()
	if err := spent(now, c); errors.Is(err, errSpent) { // each ticket would fail, and the log would say so in every round
		e := command.Env{Config: c, Data: data, Actor: now.who, Role: role, Load: now.load}
		followMerges(ctx, e, true, func() bool { return false })()
		return err
	} else if err != nil {
		return err
	}
	_, err = round(ctx, now, data, role, engine, true)
	return err
}

// spent returns errSpent when the money of c for today is used up.
func spent(now *running, c *config.Config) error {
	day := c.Limit("usd_per_day")
	if math.IsInf(day, 1) {
		return nil
	}
	used, guess, err := now.log.Today()
	if err != nil || used < day || day <= 0 {
		return err
	}
	if guess {
		return fmt.Errorf("%w; some of it is an estimate that is not billed", errSpent)
	}
	return errSpent
}

// joins says when the orchestrator looks for tickets that came after the first look of a turn: at the
// interval of --every, and never more often than lookEvery, because it only asks when it polls. With other
// projects in the round, new tickets join only while one of the first look is left. Otherwise they could
// keep the next project waiting for ever.
func joins(now *running, g *gate, in ports.Intake, others bool) func(first bool) bool {
	last := time.Now()
	return func(first bool) bool {
		if others && !first || time.Since(last) < now.every {
			return false
		}
		// The gate would hold the ticket back too, but then this round counts it as seen.
		if g.closed() != nil || g.may() != nil || spent(now, now.newest()) != nil {
			return false
		}
		last = time.Now()
		if x, ok := in.(interface{ Again() error }); ok { // an intake that reads its tickets only once
			if err := x.Again(); err != nil {
				fmt.Fprintln(os.Stderr, "new tickets cannot be read, and a later look tries again:", err)
				return false
			}
		}
		return true
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// mayOrder asks the policy whether somebody may do this to the whole factory.
func mayOrder(c *config.Config, who, role, action string) error {
	p, err := policy.Load(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "the policy cannot be read, so only the role counts:", err)
		p = &policy.File{}
	}
	if d := p.Authorize(ports.AuthRequest{Actor: who, Role: role, Action: action}); !d.Allow {
		return errors.New("refused: " + d.Reason)
	}
	return nil
}

// drain asks the run of now to end soon. As a stop, it needs no healthy settings.
func drain(c *config.Config, data, logFile, who, role string, limit time.Duration) error {
	if err := mayOrder(c, who, role, "cancel"); err != nil {
		return err
	}
	if limit <= 0 {
		return errors.New("--within must be positive")
	}
	if control.Watching(data) == nil { // before the log, which a wrong folder would get
		return control.ErrNoKeeper
	}
	log, err := audit.Open(logFile)
	if err != nil {
		return err
	}
	d, err := control.DrainKeeper(log, data, who, limit)
	if err != nil {
		return err
	}
	fmt.Printf("The run ends when each job has ended the step that it is in, at %s at the latest. The next run needs no start.\n", d.Until.Local().Format("15:04:05"))
	return nil
}

// order stops the factory or lets it go on. It needs no login and no healthy settings, because
// whoever has this terminal can also end the process.
func order(c *config.Config, data, logFile, what, who, role string, now bool) error {
	if err := mayOrder(c, who, role, map[string]string{"stop": "cancel", "start": "start"}[what]); err != nil {
		return err
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	log, err := audit.Open(logFile)
	if err != nil && what == "stop" { // stop all the same
		return errors.Join(control.Stop(data, who, now), err)
	} else if err != nil {
		return err
	}
	if what == "stop" {
		err = control.Halt(log, data, who, now)
	} else {
		err = control.Release(log, data, who)
	}
	if err != nil {
		return err
	}
	switch w := control.Watching(data); {
	case what == "stop" && now:
		fmt.Println("Stopped. Running jobs end now, and the next start goes on with them.")
	case what == "stop":
		fmt.Println("Stopped. No job starts and nothing merges. Running jobs go on to their end; stop --now ends them too.")
	case w != nil:
		fmt.Println("The factory works again.")
	default:
		fmt.Println("The factory may work again, but nothing keeps it running: use run, or run --watch.")
	}
	return nil
}
