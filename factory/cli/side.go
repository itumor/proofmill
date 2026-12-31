package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
)

// side is a round in which all projects work at the same time. It has the one set of places that they share. Each
// project has its turns as in a round without it, with a gate for each turn, and all gates ask here for a place.
type side struct {
	now   *running
	may   func() error // says why no project may start a job now
	spare *spareRoom   // see gate.spare
	since time.Time    // when the round began

	mu    sync.Mutex // it comes before the lock of each gate, and the counts of a gate only change below both
	lanes []*lane    // in the order of the routes
	// trial is the only job that may start during a pause of the breaker, whichever project it belongs to.
	trial  *trial
	starts int           // jobs that got a place
	active int           // projects that have a turn now
	over   chan struct{} // closed when active is 0, and then no project gets another turn
	last   error         // the order, the drain or the pause that ended a turn, so no project gets another one
}

// lane is one project of a side.
type lane struct {
	route int
	name  string
	gate  *gate // of its turn of now, or of the one before; its counts are the jobs of the project
	// held says that a place is kept for this project, because nobody knows yet whether it has work.
	held  bool
	waits []string // the tickets that wait at the gate; empty for a job beside the tickets
	why   string   // what they wait for, when it is not that all places are taken
	queue []string // the tickets behind them, for which the orchestrator of the project has no session yet
	last  int      // the number of its last start

	signs  bool // its turn has to give signs of life
	signed time.Time

	err        error // of its last turn
	total, bad int   // the results of its last turn
}

func newSide(now *running, c *config.Config, spare *spareRoom, may func() error) *side {
	s := &side{now: now, may: may, spare: spare, since: time.Now(), active: len(c.Routes), over: make(chan struct{})}
	for i, r := range c.Routes {
		s.lanes = append(s.lanes, &lane{route: i, name: results.Name(r), gate: &gate{}, held: true, signs: true, signed: s.since})
	}
	spare.beside(s)
	return s
}

// most is how many places the project may use.
func (l *lane) most(c *config.Config) int {
	n := places(c)
	if own := c.Routes[l.route].Parallel; own > 0 {
		n = min(n, own)
	}
	return n
}

// enter begins a turn of l with a gate of its own.
func (s *side) enter(l *lane, g *gate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.gate, l.why, l.queue = g, "", nil
}

// jobs is how many places the project has, with those that its jobs get back before any new job.
func (l *lane) jobs(most int) int {
	return max(l.gate.working, min(l.gate.working+l.gate.waking, most))
}

// capped says that the project itself may have no further place, although the factory has more, or "".
func (l *lane) capped(c *config.Config) string {
	if most := l.most(c); l.jobs(most) >= most && most < places(c) {
		return fmt.Sprintf("the project has all of its %d (routes[].parallel)", most)
	}
	return ""
}

// wants reports whether a job of the project waits for a place to begin.
func (l *lane) wants() bool { return len(l.waits) > 0 && l.gate.over == nil }

// started is how many jobs of the project began and did not end. Those that rest may still spend money.
func (l *lane) started() int { return l.gate.working + l.gate.resting }

// take gives the next free place to a new job of l, or says no. The caller holds both locks.
func (s *side) take(l *lane) bool {
	c := s.now.newest()
	all, most := places(c), l.most(c)
	mine, busy, held, others := l.jobs(most), 0, 0, false
	if l.why = l.capped(c); mine >= most {
		return false
	}
	first := true
	for _, o := range s.lanes {
		theirs := o.jobs(o.most(c))
		busy += theirs
		if o == l {
			continue
		}
		if o.held && theirs == 0 {
			held++
		}
		others = others || o.started() > 0 || o.wants()
		if o.wants() && theirs < o.most(c) && (theirs < mine || theirs == mine && o.last < l.last) {
			first = false // the free place is for the project with the fewest jobs, or that waits the longest
		}
	}
	if !first || busy+held >= all {
		return false
	}
	if others {
		if l.why = s.money(c); l.why != "" {
			return false
		}
	}
	return busy+held+1 < all || !s.spare.yield()
}

// spares reports whether a place is left for l that no job wants. The caller holds both locks.
func (s *side) spares(l *lane) bool {
	c := s.now.newest()
	if most := l.most(c); l.jobs(most) >= most {
		return false
	}
	busy, others := 0, false
	for _, o := range s.lanes {
		theirs := o.jobs(o.most(c))
		if o.wants() && theirs < o.most(c) {
			return false
		}
		if busy += theirs; o != l {
			if o.held && theirs == 0 {
				busy++
			}
			others = others || o.started() > 0
		}
	}
	return busy < places(c) && (!others || s.money(c) == "")
}

// packed reports whether the jobs that work have all places. The caller holds the lock of s.
func (s *side) packed() bool {
	busy := 0
	for _, l := range s.lanes {
		busy += l.gate.working
	}
	return busy >= places(s.now.newest())
}

// money says why the budget of the day allows no further job while others work, or "". Each job can use the whole
// usd_per_run, and two that start in the same moment would both see the same rest of the day.
func (s *side) money(c *config.Config) string {
	run, day := c.Limit("usd_per_run"), c.Limit("usd_per_day")
	started := 0
	for _, l := range s.lanes {
		started += l.started()
	}
	if started == 0 || math.IsInf(day, 1) {
		return "" // as in a round of one project, the job itself ends at the limit
	}
	used, _, err := s.now.log.Today()
	if err != nil {
		return "the use of this day cannot be read"
	}
	if used+float64(started+1)*run > day+1e-9 { // 0.3 pays for three jobs at 0.1, whatever binary fractions say
		return "the jobs that work can use up the rest of the day (usd_per_day)"
	}
	return ""
}

// crowded reports whether a job of l that rested has no place yet. The caller holds both locks.
func (s *side) crowded(l *lane) bool {
	c, busy := s.now.newest(), 0
	for _, o := range s.lanes {
		busy += o.gate.working
	}
	all := places(c)
	return l.gate.working >= l.most(c) || busy >= all || busy+1 >= all && s.spare.yield()
}

// polled is told after each look at the tracker, with the sessions that the orchestrator of the project has. One of them
// may still be on its way to the gate, also after a second look, and until then the project keeps the place that is held
// for it. waiting are the tickets for which that orchestrator has no session left.
func (s *side) polled(l *lane, running int, waiting []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.queue = waiting
	if running == 0 {
		l.held = false
	}
}

// joins says when a turn looks for new tickets, see joins in watch.go. The settings come after the look at the tickets:
// a ticket that came after a new project must not join the round that has to end for it.
func (s *side) joins(g *gate, in ports.Intake) func(first bool) bool {
	look := joins(s.now, g, in, false) // nobody waits for the end of this turn
	return func(first bool) bool { return look(first) && !s.now.stale() }
}

// run gives every project its turns. With watch, a project is looked at again while others still work. It ends when no
// project works any more, and returns what went wrong in the last turn of each one, and what stopped all of them.
func (s *side) run(ctx context.Context, watch bool, one func(ctx context.Context, l *lane) error) (problems []error, stop error) {
	told := make(chan struct{})
	go func() {
		defer close(told)
		s.tell(ctx)
	}()
	var all sync.WaitGroup
	for _, l := range s.lanes {
		all.Go(func() {
			for failures := 0; ; {
				err := s.turn(ctx, l, one)
				if failures++; err == nil {
					failures = 0
				}
				if !watch || !s.again(ctx, l, pause(s.now.every, failures)) {
					return
				}
			}
		})
	}
	all.Wait()
	<-told
	for _, l := range s.lanes {
		if l.err != nil && !stops(l.err) {
			problems = append(problems, fmt.Errorf("route %d: %w", l.route+1, l.err))
		}
	}
	return problems, s.last
}

// stops reports whether err holds for all projects: the order of a person, a drain or the pause of the breaker.
func stops(err error) bool {
	o, d, p := (*control.Order)(nil), (*control.Drain)(nil), (*control.Pause)(nil)
	return errors.As(err, &o) || errors.As(err, &d) || errors.As(err, &p)
}

// turn is one turn of a project. What goes wrong in it is not the end of the others.
func (s *side) turn(ctx context.Context, l *lane, one func(ctx context.Context, l *lane) error) (err error) {
	defer func() {
		if p := recover(); p != nil { // see turn in watch.go, which cannot catch it from here
			err = fmt.Errorf("the turn broke off: %v", p)
		}
		s.end(ctx, l, err)
	}()
	l.total, l.bad = 0, 0
	ctx = s.signing(ctx, l)
	err = one(ctx, l)
	for errors.Is(err, errSwitched) && ctx.Err() == nil {
		err = one(ctx, l) // the jobs that did not start yet, with the new switches
	}
	return err
}

func (s *side) end(ctx context.Context, l *lane, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := l.err
	l.err, l.held, l.signs, l.queue = err, false, false, nil
	if s.active--; s.active == 0 {
		close(s.over)
	}
	switch o := (*control.Order)(nil); {
	case err == nil:
	case stops(err):
		if s.last == nil || errors.As(err, &o) {
			s.last = err
		}
	case s.active > 0 && ctx.Err() == nil && (before == nil || before.Error() != err.Error()): // else the end of the round tells it
		fmt.Fprintf(os.Stderr, "route %d, while the other projects go on: %v\n", l.route+1, err)
	}
}

// again waits until l may have its next turn. It says no when no other project works any more, because then the round
// is over.
func (s *side) again(ctx context.Context, l *lane, wait time.Duration) bool {
	for next := time.Now().Add(wait); ; next = time.Now().Add(max(s.now.every, glance)) {
		for time.Now().Before(next) {
			select {
			case <-s.over:
				return false
			case <-ctx.Done():
				return false
			case <-time.After(min(glance, max(time.Until(next), 0))):
			}
		}
		if s.may() != nil || s.now.stale() || spent(s.now, s.now.newest()) != nil {
			continue
		}
		s.mu.Lock()
		ok := s.active > 0 && s.last == nil
		if ok {
			s.active++
			l.signs, l.signed = true, time.Now()
		}
		s.mu.Unlock()
		return ok
	}
}

// silent is how long a turn can go without a sign of life before the whole factory gives none.
var silent = 5 * time.Minute

// signing lets the loop of l give signs of life. One loop that turns must not hide another one that hangs, so the
// factory gives a sign only while all of them do.
func (s *side) signing(ctx context.Context, l *lane) context.Context {
	return context.WithValue(ctx, signKey{}, func() {
		s.mu.Lock()
		l.signed = time.Now()
		hangs := slices.ContainsFunc(s.lanes, func(o *lane) bool { return o.signs && time.Since(o.signed) > silent })
		s.mu.Unlock()
		if !hangs {
			sign(ctx)
		}
	})
}

// noLoop says that the orchestrator of l did not start, so nobody can expect signs from it.
func (s *side) noLoop(l *lane) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l.signs = false
}

// tell stores who has the places and who waits for one, whenever that changes.
func (s *side) tell(ctx context.Context) {
	if s.now.say == nil { // a single run has no place to store it
		return
	}
	var was *control.Places
	say := func(p *control.Places) { s.now.say(func(w *control.Watch) { w.Places = p }) }
	for {
		if is := s.floor(); !reflect.DeepEqual(is, was) {
			say(is)
			was = is
		}
		select {
		case <-s.over:
			if ctx.Err() == nil {
				say(nil)
			}
			return
		case <-ctx.Done(): // the process ends, and somebody else may have the folder soon
			return
		case <-time.After(glance):
		}
	}
}

func (s *side) floor() *control.Places {
	c := s.now.newest()
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &control.Places{}
	for _, l := range s.lanes {
		if n := l.gate.working; n > 0 {
			p.Taken = append(p.Taken, control.Taken{Project: l.name, Jobs: n})
		}
		if l.gate.over != nil { // no job starts any more
			continue
		}
		for _, ticket := range l.waits {
			if ticket == "" {
				ticket = "the repair of an open request"
			}
			p.Waits = append(p.Waits, control.Queued{Ticket: ticket, Project: l.name, Why: l.why})
		}
		why := l.capped(c)
		if why == "" && l.wants() {
			why = l.why // what holds back the ticket before them
		}
		for _, ticket := range l.queue {
			if !slices.Contains(l.waits, ticket) && !slices.Contains(l.gate.active, ticket) { // else it got its session since the last look
				p.Waits = append(p.Waits, control.Queued{Ticket: ticket, Project: l.name, Why: why})
			}
		}
	}
	return p
}

// free reports whether a replay may have a place: no ticket wants it, and every project had its first look.
func (s *side) free(idle bool) bool {
	c, jobs := s.now.newest(), 0
	for _, l := range s.lanes {
		if l.held {
			return false
		}
		jobs += min(l.gate.working+l.gate.waking+len(l.waits), max(l.most(c), l.gate.working))
	}
	early := s.active == 0 && !idle || s.active > 0 && time.Since(s.since) < 10*glance
	return !early && s.trial == nil && jobs < places(c)
}
