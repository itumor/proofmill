package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/alarm"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/memory"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
	"github.com/itumor/proofmill/factory/results"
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
	// spare is the place of a replay that tests a lesson. It is one of the places, and a ticket gets it back. Nil: no
	// lesson is tested.
	spare *spareRoom
	// side has the places while other projects work at the same time, and lane is the project there. Nil: the project
	// has its turn alone.
	side *side
	lane *lane

	mu      sync.Mutex
	active  []string // the tickets of the jobs that started and did not end; empty for a job beside them
	trial   *trial   // the only job that may start during a pause, while it runs
	working int
	resting int   // jobs that wait for a forge or for the files of another job, and so work on nothing
	waking  int   // those of them that want to go on, before any new job
	wanting int   // jobs that wait for a place to begin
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

// lock takes what guards the counts. The returned function gives it back.
func (g *gate) lock() (unlock func()) {
	if g.side == nil {
		g.mu.Lock()
		return g.mu.Unlock
	}
	g.side.mu.Lock()
	g.mu.Lock()
	return func() {
		g.mu.Unlock()
		g.side.mu.Unlock()
	}
}

// ran reports whether key is a job of this gate. The log has the jobs of all projects, and two trackers can both
// have a ticket 7.
func (g *gate) ran(key string) bool {
	return g.side == nil || g.Router == nil || slices.ContainsFunc(g.Results(), func(r router.Result) bool { return r.Ticket == key })
}

// Do runs one job. When it may not start, it waits for the end of the turn, which comes when the last
// running job has ended. A ticket that is only asked again whether it still waits for another one does not wait here:
// without a free place it is asked later.
func (g *gate) Do(ctx context.Context, issue domain.Issue) (domain.TokenUsage, error) {
	if g.Waits(issue.Identifier) {
		if in, _ := g.start(issue.Identifier, true); !in {
			return domain.TokenUsage{}, errors.New("no place is free to ask whether the ticket still waits")
		}
	} else if !g.enterFor(ctx, issue.Identifier) {
		<-ctx.Done()
		return domain.TokenUsage{}, ctx.Err()
	}
	defer g.leaveFor(ctx, issue.Identifier)
	return g.Router.Do(ctx, issue)
}

func (g *gate) leave() { g.leaveFor(context.Background(), "") }

// leaveFor ends the job of a ticket. ctx is the one it ran with.
func (g *gate) leaveFor(ctx context.Context, ticket string) {
	defer g.lock()()
	g.working--
	if i := slices.Index(g.active, ticket); i >= 0 {
		g.active = slices.Delete(g.active, i, i+1)
	}
	t := g.trial
	if t == nil || t.ticket != ticket {
		return
	}
	g.trial = nil
	if g.side != nil {
		g.side.trial = nil
	}
	key, state, err := t.State(func(key string) bool { return t.mine(key) && g.ran(key) })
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
	defer g.want(ticket)()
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

// want counts a job that waits for a place, until the returned function is called.
func (g *gate) want(ticket string) (done func()) {
	defer g.lock()()
	g.wanting++
	if g.lane != nil {
		g.lane.waits = append(g.lane.waits, ticket)
		g.lane.held = g.lane.held && ticket == "" // from now on the ticket itself claims a place
	}
	return func() {
		defer g.lock()()
		g.wanting--
		if g.lane != nil {
			i := slices.Index(g.lane.waits, ticket)
			g.lane.waits = slices.Delete(g.lane.waits, i, i+1)
		}
	}
}

// waits reports whether a job waits for a place that another project has.
func (g *gate) waits() bool {
	defer g.lock()()
	return g.side != nil && g.wanting > 0
}

func (g *gate) try() (in, over bool) { return g.tryFor("") }

func (g *gate) tryFor(ticket string) (in, over bool) { return g.start(ticket, false) }

// start gives a place to a job, when there is one. With asks, the ticket may have to wait on for another one, so it
// only gets a place that nobody else wants, and a replay goes on beside it, see goesOn.
func (g *gate) start(ticket string, asks bool) (in, over bool) {
	defer g.lock()()
	if g.over == nil {
		why := g.may()
		if p := (*control.Pause)(nil); (g.trial != nil || g.side != nil && g.side.trial != nil) && errors.As(why, &p) {
			if g.lane != nil {
				g.lane.why = "one job tries first whether the factory can go on (breaker)"
			}
			return false, false // the end of the trial decides
		}
		g.over = why
	}
	if g.over != nil {
		return false, true
	}
	switch {
	case asks && g.side != nil:
		if !g.side.spares(g.lane) {
			return false, false
		}
	case asks:
		if g.wanting > 0 || g.places != nil && g.working+g.waking >= g.places() {
			return false, false
		}
	case g.side == nil && g.full(g.working+g.waking) || g.side != nil && !g.side.take(g.lane):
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
			if g.side != nil {
				g.side.trial = g.trial
			}
		}
	}
	if g.side != nil {
		g.side.starts++
		g.lane.last = g.side.starts
	}
	g.active = append(g.active, ticket)
	g.working++
	return true, false
}

// goesOn is told when a ticket that was asked again got past its wait. From now on it is a job like any other, so a
// replay that has its place goes.
func (g *gate) goesOn() {
	defer g.lock()()
	if g.side != nil && g.side.packed() || g.side == nil && g.places != nil && g.working >= g.places() {
		g.spare.yield()
	}
}

// full reports whether so many jobs leave no place for one more. When a replay has the last place, it has to go,
// and the place is free a moment later. The caller holds the lock.
func (g *gate) full(jobs int) bool {
	if g.places == nil {
		return false
	}
	n := g.places()
	return jobs+1 >= n && g.spare.yield() || jobs >= n
}

// crowded reports whether a job that rested has no place yet. The caller holds the lock.
func (g *gate) crowded() bool {
	if g.side != nil {
		return g.side.crowded(g.lane)
	}
	return g.full(g.working)
}

// rest gives the place of a job to another one while it only waits. back waits until it has a place again.
// When ctx ends first, the job counts as working too, because it comes to its end now.
func (g *gate) rest() (back func(ctx context.Context) error) {
	defer g.lock()()
	g.working--
	g.resting++
	return func(ctx context.Context) error {
		unlock := g.lock()
		defer func() { unlock() }()
		g.waking++
		for ctx.Err() == nil && g.crowded() {
			unlock()
			sleep(ctx, glance)
			unlock = g.lock()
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
	defer g.lock()()
	return min(g.resting, g.places())
}

// drain is shut for a run that ends soon. A replay would not come to its end, so it ends before its next model.
func (g *gate) drain(why error) {
	g.shut(why)
	g.spare.yield()
}

func (g *gate) shut(why error) {
	defer g.lock()()
	if o := (*control.Order)(nil); !errors.As(g.over, &o) {
		g.over = why
	}
}

func (g *gate) closed() error {
	defer g.lock()()
	return g.over
}

// empty reports whether no job runs and none will.
func (g *gate) empty() bool {
	defer g.lock()()
	return g.over != nil && g.working == 0 && g.resting == 0
}

// idle reports whether every job that runs only waits.
func (g *gate) idle() bool {
	defer g.lock()()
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

// alarmEvery is how often the factory looks for something that a person has to hear of.
var alarmEvery = time.Minute

// call starts the alarm beside the rounds, so that a slow webhook delays none of them. The returned function
// ends it. Without an address in the environment it does nothing.
func call(ctx context.Context, now *running, data string) (end func()) {
	say := func(err error) { fmt.Fprintln(os.Stderr, "the alarm:", err) }
	a, err := alarm.New(data, os.Getenv(alarm.Variable))
	if err != nil {
		say(err)
	}
	if a == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	over := make(chan struct{})
	go func() {
		defer close(over)
		a.Watch(ctx, alarmEvery, func(at time.Time) ([]*results.Job, error) {
			recs, err := now.log.Records()
			if err != nil {
				return nil, err
			}
			return results.Need(results.Of(recs, now.last(), at), at, results.Recent), nil
		}, say)
	}()
	return func() { cancel(); <-over }
}

// renewEvery is how often the factory renews the reservations of its tickets.
var renewEvery = reserve.Pause

// renew starts the care for the reserved tickets beside the rounds, so that a long job, a pause or a stop loses none
// of them. The returned function ends it. It does nothing while no project has reserve_tickets.
func renew(ctx context.Context, now *running, data string) (end func()) {
	ctx, cancel := context.WithCancel(ctx)
	over := make(chan struct{})
	go func() {
		defer close(over)
		tick := time.NewTicker(renewEvery)
		defer tick.Stop()
		told := map[string]string{} // by project, so that a server that is away is no news each time
		for ctx.Err() == nil {
			c := now.last()
			for i, r := range c.Routes {
				if !r.ReserveTickets || ctx.Err() != nil {
					continue
				}
				problem, name := "", c.Folder(i)
				env := ports.Env{Config: c, Route: r, Data: filepath.Join(data, name), Record: func(action, job string, detail any) error {
					_, err := now.log.Append(now.who, action, job, detail)
					return err
				}}
				if err := router.Renewals(ctx, env); err != nil && ctx.Err() == nil {
					problem = err.Error()
				}
				if problem != "" && problem != told[name] {
					fmt.Fprintln(os.Stderr, "the reservations of the tickets, tried again soon:", router.Visible(problem))
				}
				told[name] = problem
			}
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); <-over }
}

// last returns the settings in use without a look at the file.
func (l *running) last() *config.Config {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.c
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
	defer call(ctx, now, data)()
	defer renew(ctx, now, data)()
	// Not before begin: a factory that cannot start gives no sign. The alarm runs beside the rounds and gets none.
	ctx = signing(ctx, k.Sign)
	say := func(change func(w *control.Watch)) {
		if err := k.Say(change); err != nil {
			fmt.Fprintln(os.Stderr, "the panel cannot see what this process does:", err)
		}
	}
	now.say = say
	fmt.Fprintln(os.Stderr, "the factory keeps running")
	paused := "" // what was told about the pause of the breaker
	for failures, told := 0, false; ctx.Err() == nil; {
		sign(ctx)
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
			sign(ctx)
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

// asks says whether tickets that wait for another one may be asked again now. A pause of the breaker counts until its
// trial has ended, because a ticket that may only wait on is no trial.
func asks(now *running, g *gate, data string) func() bool {
	return func() bool {
		if g.breaker != nil {
			if p, err := control.Paused(data); p != nil || err != nil {
				return false
			}
		}
		return g.closed() == nil && g.may() == nil && spent(now, now.newest()) == nil && (g.side == nil || !now.stale())
	}
}

// spareRoom is the one place in which a round tests lessons, see memory.Learn. It outlives the gates of the round.
type spareRoom struct {
	mu     sync.Mutex
	gate   *gate              // of the project that has its turn
	since  time.Time          // when that turn began
	side   *side              // instead of gate, while the projects work at the same time
	idle   bool               // all projects had their turn, and nothing works
	replay context.CancelFunc // ends the replay that has the place; nil: nobody has it
}

// turn says whose gate counts now. Without one, idle says whether the place is free.
func (s *spareRoom) turn(g *gate, idle bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate, s.since, s.idle = g, time.Now(), idle
}

// beside says that the projects of side all work at the same time now.
func (s *spareRoom) beside(d *side) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.side = d
}

// yield ends the replay, because somebody wants its place. It reports whether there was one. The caller tries
// again until the replay has left.
func (s *spareRoom) yield() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replay == nil {
		return false
	}
	s.replay()
	return true
}

// take waits for a free place. ok is false when may says no.
func (s *spareRoom) take(ctx context.Context, may func() bool) (held context.Context, free func(), ok bool) {
	for ctx.Err() == nil && may() {
		if held, free, ok := s.try(ctx); ok {
			return held, free, true
		}
		sleep(ctx, glance)
	}
	return ctx, func() {}, false
}

func (s *spareRoom) try(ctx context.Context) (held context.Context, free func(), ok bool) {
	s.mu.Lock()
	g, d, idle := s.gate, s.side, s.idle
	// The tickets that wait already come first, and the orchestrator needs a moment to find them.
	early := g == nil && !s.idle || g != nil && time.Since(s.since) < 10*glance
	s.mu.Unlock()
	if d != nil { // its lock comes first too
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.free(idle) {
			return nil, nil, false
		}
	} else if early {
		return nil, nil, false
	}
	if g != nil { // its lock comes first everywhere
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.over != nil || g.trial != nil || g.places != nil && g.working+g.waking+g.wanting >= g.places() {
			return nil, nil, false
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate != g || s.side != d || s.replay != nil {
		return nil, nil, false
	}
	held, s.replay = context.WithCancel(ctx)
	return held, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.replay()
		s.replay = nil
	}, true
}

// lessons is the learning beside the jobs of one round.
type lessons struct {
	spare *spareRoom
	may   func() bool
	stop  context.CancelFunc
	done  chan struct{}
	err   error // of memory.Learn, once done is closed
	now   *running
}

// notBefore is where the running factory keeps the time before which no round learns, after an error. No
// ticket has such a name.
const notBefore = "\x00lessons"

// learn starts it, when c wants it. A nil *lessons does nothing.
func learn(ctx context.Context, now *running, c *config.Config, data, role string) *lessons {
	if at, err := time.Parse(time.RFC3339Nano, now.heard(notBefore)); !memory.Learns(c) || err == nil && time.Now().Before(at) {
		return nil
	}
	was, err := now.load()
	if err != nil {
		return nil
	}
	ctx, stop := context.WithCancel(ctx)
	l := &lessons{spare: &spareRoom{}, stop: stop, done: make(chan struct{}), now: now, may: func() bool {
		if control.Stopped(data) != nil || control.Draining(data) != nil || spent(now, now.newest()) != nil {
			return false
		}
		if p, err := control.Paused(data); c.Feature("breaker").On && (p != nil || err != nil) {
			return false // the trial is for a ticket
		}
		is, err := now.load() // a changed file counts from the next round on, and learn may be off in it
		return err == nil && reflect.DeepEqual(is, was)
	}}
	go func() {
		defer close(l.done)
		defer func() { // a lesson must not end the factory
			if p := recover(); p != nil {
				l.err = fmt.Errorf("the learning broke off: %v", p)
			}
		}()
		l.err = memory.Learn(ctx, command.Env{Config: c, Data: data, Actor: now.who, Role: role, Load: now.load},
			func(ctx context.Context) (context.Context, func(), bool) { return l.spare.take(ctx, l.may) })
	}()
	return l
}

// place is the spare place for the gates of the round.
func (l *lessons) place() *spareRoom {
	if l == nil {
		return nil
	}
	return l.spare
}

// wait keeps a round open while a lesson is tested and no job works, until it is time to look for tickets
// again. It reports whether the round has to look. Without it, the end of the round would end each replay.
func (l *lessons) wait(ctx context.Context) bool {
	if l == nil {
		return false
	}
	select {
	case <-l.done:
		return false
	default:
	}
	l.spare.turn(nil, true)
	defer l.spare.turn(nil, false)
	for next := time.Now().Add(l.now.every); time.Now().Before(next); {
		if ctx.Err() != nil || !l.may() {
			return false
		}
		sign(ctx)
		sleep(ctx, min(glance, time.Until(next)))
	}
	return ctx.Err() == nil
}

// end stops the learning and waits for it. The next round goes on with it.
func (l *lessons) end() {
	if l == nil {
		return
	}
	l.stop()
	<-l.done
	if l.err != nil {
		fmt.Fprintln(os.Stderr, "learning from jobs:", l.err)
		l.now.tell(notBefore, time.Now().Add(most).Format(time.RFC3339Nano))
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
