package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/waittest"
)

func init() {
	ports.Register("plan", "yard", func(ports.Env) (ports.Planner, error) { return theYard, nil })
}

// theYard is the yard of the test that runs now.
var theYard *yard

// yard is a desk for several projects. The ticket one-3 belongs to the project one.
type yard struct {
	*desk
	mu   sync.Mutex
	jobs map[string]int // of each project, now
	top  map[string]int // the most at the same time
	hook func(project string) int
}

func projectOf(key string) string { name, _, _ := strings.Cut(key, "-"); return name }

func (y *yard) Plan(ctx context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	name := projectOf(in.Ticket.Key)
	y.count(name, 1)
	defer y.count(name, -1)
	return y.desk.Plan(ctx, in)
}

func (y *yard) count(name string, n int) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.jobs[name] += n
	y.top[name] = max(y.top[name], y.jobs[name])
}

func (y *yard) now(name string) int {
	y.mu.Lock()
	defer y.mu.Unlock()
	return y.jobs[name]
}

// engine is the one of the desk. All projects together look less often, so the time between two looks is another one.
func (y *yard) engine(ctx context.Context, args []string, out, bad io.Writer) int {
	flow := args[len(args)-1]
	b, err := os.ReadFile(flow)
	if err == nil {
		err = os.WriteFile(flow, regexp.MustCompile(`"interval_ms": \d+`).ReplaceAll(b, []byte(`"interval_ms": 10000`)), 0o600)
	}
	if err != nil {
		y.t.Error(err)
		return 1
	}
	if y.hook != nil {
		if code := y.hook(filepath.Base(filepath.Dir(flow))); code != 0 {
			return code
		}
	}
	return y.desk.engine(ctx, args, out, bad)
}

// yardFile is a factory whose projects work side by side. own has more settings for the route of a project.
func yardFile(own map[string]string, more string, names ...string) string {
	text := "version: 1\nconnections:\n  forge: { type: gitea, url: \"http://127.0.0.1:1\", token: \"env:PROOFMILL_TEST_FORGE\" }\n"
	routes := "routes:\n"
	for _, name := range names {
		text += fmt.Sprintf("  %s: { type: file, path: ./%s }\n", name, name)
		routes += fmt.Sprintf("  - name: %s\n    from: { connection: %s }\n    to: { connection: forge, repos: [a/%s] }\n    pack: [go]\n%s", name, name, name, own[name])
	}
	return text + routes + "features:\n  sandbox: { on: true, provider: docker, image: alpine, command: [sh, work.sh] }\n  plan: { on: true, provider: yard }\n  scheduler: { on: true, side_by_side: true }\n" + more
}

func newYard(t *testing.T, text string, names ...string) *yard {
	t.Helper()
	y := &yard{desk: newDesk(t, text), jobs: map[string]int{}, top: map[string]int{}}
	for _, name := range names {
		if err := os.Mkdir(filepath.Join(y.dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	theYard = y
	return y
}

func (y *yard) tickets(project string, n int) {
	for i := range n {
		y.ticket(project, fmt.Sprintf("%s-%d", project, i+1))
	}
}

// watch is run --watch. It returns its exit code.
func (y *yard) watch(every time.Duration) <-chan int {
	y.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	code, gone := make(chan int, 1), make(chan struct{})
	go func() {
		defer close(gone)
		code <- y.command(ctx, "run", "--watch", "--every", every.String())
	}()
	y.t.Cleanup(func() {
		cancel()
		waittest.Receive(y.t, gone, "the end of the factory")
	})
	return code
}

func (y *yard) command(ctx context.Context, args ...string) int {
	return Main(ctx, append([]string{"--config", filepath.Join(y.dir, "factory.yaml"), "--data", y.data}, args...), y.engine)
}

// begins receives n starts, in any order.
func (y *yard) begins(n int, when string) (keys []string) {
	y.t.Helper()
	for range n {
		keys = append(keys, waittest.Receive(y.t, y.started, "a start "+when))
	}
	slices.Sort(keys)
	return keys
}

func (y *yard) total() int {
	y.desk.mu.Lock()
	defer y.desk.mu.Unlock()
	return y.most
}

func TestSideBySideSecondProjectStarts(t *testing.T) {
	y := newYard(t, yardFile(nil, "", "one", "two"), "one", "two")
	y.ticket("one", "one-1")
	y.watch(tick)
	y.starts("one-1", "first")
	y.nothing("although there is no other ticket")
	y.ticket("two", "two-1")
	y.starts("two-1", "while the long job of the first project works")
	y.ticket("one", "one-2")
	y.starts("one-2", "in the first project, which looks for new tickets too")
	y.free("two-1")
	y.ticket("two", "two-2")
	for y.begins(1, "of the next ticket of the second project")[0] != "two-2" { // two-1 failed, so it is still in the queue
	}
	if y.now("one") != 2 {
		t.Error("the jobs of the first project did not go on")
	}
}

func TestSideBySideSharesSixPlaces(t *testing.T) {
	names := []string{"one", "two", "three"}
	y := newYard(t, yardFile(nil, "limits: { parallel: 6, usd_per_day: none }\n", names...), names...)
	left := map[string]int{}
	for _, name := range names {
		y.tickets(name, 20)
		left[name] = 20
	}
	y.watch(time.Hour) // each project gets one turn
	var work []string  // the jobs that work, the oldest first
	seen := map[string]bool{}
	start := func(when string) {
		t.Helper()
		key := y.begins(1, when)[0]
		if seen[key] {
			t.Fatal(key, "started twice")
		}
		seen[key] = true
		left[projectOf(key)]--
		work = append(work, key)
	}
	for range 6 {
		start("of the first six")
	}
	y.nothing("while all places are taken")
	waittest.Until(t, func() error { // the panel knows it
		w := control.Watching(y.data)
		if w == nil || w.Places == nil || len(w.Places.Waits) == 0 {
			return errors.New("no ticket waits for a place")
		}
		n := 0
		for _, p := range w.Places.Taken {
			n += p.Jobs
		}
		if n != 6 || len(w.Places.Taken) != 3 {
			return fmt.Errorf("the places: %+v", w.Places)
		}
		return nil
	})
	for len(work) > 0 {
		for _, name := range names {
			if n := y.now(name); n == 0 && left[name] > 0 {
				t.Fatalf("%s has %d tickets and no job, %v work", name, left[name], work)
			}
		}
		y.free(work[0])
		work = work[1:]
		if len(seen) < 60 {
			start("in the place of a job that ended")
		}
	}
	if got := y.total(); got != 6 {
		t.Error(got, "jobs worked at the same time, want 6")
	}
}

// rail is a side without the orchestrator, with a gate for each project.
func rail(t *testing.T, text string) (s *side, gates []*gate, file string) {
	t.Helper()
	quick(t)
	now, file, _ := under(t, text)
	now.told = map[string]string{}
	s = newSide(now, now.newest(), nil, func() error { return nil })
	for _, l := range s.lanes {
		g := &gate{may: func() error { return nil }, places: func() int { return l.most(now.newest()) }, side: s, lane: l}
		s.enter(l, g)
		s.polled(l, 0, nil)
		gates = append(gates, g)
	}
	return s, gates, file
}

// shows waits until the stored places say that n tickets of the project wait, because it has all of its own places.
func (y *yard) shows(project string, n int) {
	y.t.Helper()
	waittest.Until(y.t, func() error {
		w := control.Watching(y.data)
		if w == nil || w.Places == nil || len(w.Places.Waits) != n {
			return fmt.Errorf("want %d tickets that wait: %+v", n, w)
		}
		for _, q := range w.Places.Waits {
			if q.Project != project || !strings.Contains(q.Why, "all of its 2 (routes[].parallel)") {
				return fmt.Errorf("the reason is missing: %+v", q)
			}
		}
		return nil
	})
}

func TestSideBySideKeepsToTheProjectLimit(t *testing.T) {
	own := map[string]string{"one": "    parallel: 2\n"}
	const more = "limits: { parallel: 5, usd_per_day: none }\n"
	y := newYard(t, yardFile(own, more, "one", "two"), "one", "two")
	y.tickets("one", 6)
	y.watch(tick)
	work, began := y.begins(2, "of the first two"), 2
	y.shows("one", 4) // also those for which the orchestrator has no session
	y.ticket("one", "one-7")
	y.shows("one", 5) // and one that comes while the project has all of its places
	for ; len(work) > 0; work = work[1:] {
		if began < 7 {
			began++
			y.nothing("although the project has its two places")
			y.free(work[0])
			work = append(work, y.begins(1, "of the next one")...)
			continue
		}
		y.free(work[0])
	}
	y.mu.Lock()
	defer y.mu.Unlock()
	if y.top["one"] != 2 {
		t.Error(y.top["one"], "jobs of the project worked at the same time, want 2")
	}
}

// A job that rests, one that solves a conflict and one that repairs an update keep to it too.
func TestSideBySideRestsWithinTheProjectLimit(t *testing.T) {
	own := map[string]string{"one": "    parallel: 2\n"}
	const more = "limits: { parallel: 5, usd_per_day: none }\n"
	s, gates, file := rail(t, yardFile(own, more, "one", "two"))
	one, two := gates[0], gates[1]
	in := func(g *gate, ticket string) bool { ok, _ := g.tryFor(ticket); return ok }
	if !in(one, "1") || !in(one, "") || in(one, "2") || in(one, "") {
		t.Fatal("a ticket and the repair of a request do not share the two places of the project")
	}
	done := one.want("2")
	in(one, "2")
	if f := s.floor(); len(f.Waits) != 1 || !strings.Contains(f.Waits[0].Why, "routes[].parallel") {
		t.Errorf("nobody says why the ticket waits: %+v", f)
	}
	done()
	if !in(two, "3") || !in(two, "4") || !in(two, "") || in(two, "5") {
		t.Fatal("the other project does not get the three places that are left")
	}
	back := one.rest()
	if !in(one, "2") {
		t.Fatal("nobody gets the place of a job that rests")
	}
	two.leaveFor(t.Context(), "3")
	woke := make(chan error, 1)
	go func() { woke <- back(t.Context()) }()
	waittest.Never(t, woke, 30*time.Millisecond, "a third job of the project, although the factory has a free place")
	if in(one, "6") || !in(two, "7") {
		t.Error("the job that wants to go on takes a place from the other project")
	}
	two.leaveFor(t.Context(), "4")
	one.leaveFor(t.Context(), "2")
	if err := waittest.Receive(t, woke, "the place of the job that rested"); err != nil {
		t.Fatal(err)
	}
	if one.working != 2 || in(one, "8") {
		t.Error("the project has", one.working, "jobs, want 2")
	}

	// A new number counts from the next job on.
	own["one"] = "    parallel: 3\n"
	if err := os.WriteFile(file, []byte(yardFile(own, more, "one", "two")), 0o600); err != nil {
		t.Fatal(err)
	}
	if !in(one, "8") {
		t.Error("the new number of places does not count")
	}
}

func TestSideBySideKeepsToTheDayBudget(t *testing.T) {
	const more = "limits: { parallel: 6, usd_per_run: 5, usd_per_day: 12 }\n"
	names := []string{"one", "two", "three"}
	try := func(spent float64, want int) {
		t.Helper()
		// One job of each project, because the budget is only held while another project works.
		s, gates, _ := rail(t, yardFile(nil, more, "a", "b", "c", "d", "e", "f"))
		if spent > 0 {
			if _, err := s.now.log.Append("test", "usage", "T-1", map[string]any{"usage": map[string]any{"usd": spent, "measured": true}}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		begin, got := make(chan struct{}), make(chan bool, 6)
		for i := range cap(got) {
			go func() {
				<-begin
				got <- gates[i].enterFor(ctx, fmt.Sprint(i))
			}()
		}
		close(begin) // all of them at the same moment
		for range want {
			if !waittest.Receive(t, got, "a start") {
				t.Fatal("a job may not start")
			}
		}
		waittest.Never(t, got, 30*time.Millisecond, fmt.Sprintf("one more start after %v dollars and %d jobs", spent, want))
		waittest.Until(t, func() error {
			if f := s.floor(); len(f.Waits) != 6-want || !slices.ContainsFunc(f.Waits, func(q control.Queued) bool { return strings.Contains(q.Why, "usd_per_day") }) {
				return fmt.Errorf("the budget is not the reason: %+v", f)
			}
			return nil
		})
		stop()
		for range cap(got) - want {
			waittest.Receive(t, got, "the end of a job that waits")
		}
	}
	try(0, 2)  // 12 pays for two jobs at 5
	try(3, 1)  // and the rest of the day for one
	try(11, 1) // the first job starts as it does without other projects, and ends itself at the limit

	y := newYard(t, yardFile(nil, more, names...), names...)
	for _, name := range names {
		y.tickets(name, 2)
	}
	y.watch(time.Hour)
	work := y.begins(2, "of the first two")
	y.nothing("that the budget of the day cannot pay")
	y.free(work[0])
	y.begins(1, "after the end of a job that cost nothing")
	if got := y.total(); got != 2 {
		t.Error(got, "jobs worked at the same time, want 2")
	}
}

func TestSideBySideDrainAndStop(t *testing.T) {
	y := newYard(t, yardFile(nil, "", "one", "two"), "one", "two")
	y.ticket("one", "one-1")
	y.ticket("two", "two-1")
	code := y.watch(tick)
	both := []string{"one-1", "two-1"}
	if got := y.begins(2, "of both projects"); !slices.Equal(got, both) {
		t.Fatal(got, "started")
	}
	if got := y.command(t.Context(), "drain"); got != 0 {
		t.Fatal("the drain ended with code", got)
	}
	y.ticket("one", "one-2")
	y.nothing("after the drain")
	y.free("one-1")
	waittest.Never(t, code, 30*tick, "the end of the run below the step of the second project")
	y.free("two-1")
	if got := waittest.Receive(t, code, "the end of the run"); got != 0 {
		t.Error("the run ended with code", got)
	}
	y.nothing("after the end of the run")

	// The next run goes on with each project, and nobody has to start the factory.
	y.ticket("two", "two-2")
	y.watch(tick)
	for want := map[string]bool{"one-2": true, "two-2": true}; len(want) > 0; {
		delete(want, y.begins(1, "of the next run")[0])
	}
	if y.now("one") == 0 || y.now("two") == 0 {
		t.Error("not every project has a job")
	}
	if got := y.command(t.Context(), "stop", "--now"); got != 0 {
		t.Fatal("the stop ended with code", got)
	}
	waittest.Until(t, func() error { // nobody lets the two go, so only the stop can end them
		if one, two := y.now("one"), y.now("two"); one+two > 0 {
			return fmt.Errorf("%d and %d jobs still work", one, two)
		}
		return nil
	})
	waittest.Until(t, func() error { // a job that had its place before the stop can still be on its way to its first step
		if w := control.Watching(y.data); w == nil || w.Working {
			return errors.New("the round has not ended")
		}
		return nil
	})
	for len(y.started) > 0 { // of jobs that were free before the stop
		<-y.started
	}
	y.nothing("after the stop")
	if got := y.command(t.Context(), "start"); got != 0 {
		t.Fatal("the start ended with code", got)
	}
	for want := map[string]bool{"one-2": true, "two-2": true}; len(want) > 0; {
		delete(want, y.begins(1, "after the start")[0])
	}
}

func TestSideBySideTrackerErrorStaysAlone(t *testing.T) {
	y := newYard(t, yardFile(nil, "", "one", "two"), "one")
	broken := filepath.Join(y.dir, "two") // a file, so the tracker cannot read its tickets
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	y.ticket("one", "one-1")
	y.watch(tick)
	y.starts("one-1", "although the tracker of the other project fails")
	y.nothing("of the project whose tickets cannot be read")
	y.ticket("one", "one-2")
	y.starts("one-2", "after some errors of the other project")
	if err := errors.Join(os.Remove(broken), os.Mkdir(broken, 0o700)); err != nil {
		t.Fatal(err)
	}
	y.ticket("two", "two-1")
	y.starts("two-1", "when its tracker works again, while the other project still works")
	if y.now("one") != 2 {
		t.Error("the error ended a job of the other project")
	}
}

// What breaks off in the turn of one project ends neither the process nor the others, and the end of the round tells it.
func TestSideBySideAnErrorOfOneTurn(t *testing.T) {
	for name, hook := range map[string]func() int{
		"the orchestrator could not start": func() int { return 1 },
		"the turn broke off":               func() int { panic("a ticket that nobody thought of") },
	} {
		t.Run(name, func(t *testing.T) {
			y := newYard(t, yardFile(nil, "", "one", "two"), "one", "two")
			c, err := y.load()
			if err != nil {
				t.Fatal(err)
			}
			y.hook = func(folder string) int {
				if folder == c.Folder(1) {
					return hook()
				}
				return 0
			}
			y.ticket("one", "one-1")
			y.ticket("two", "two-1")
			over := make(chan error, 1)
			go func() {
				over <- jobs(t.Context(), c, y.load, y.data, audit.File(y.data), "test", "operator", y.engine)
			}()
			y.starts("one-1", "in the other project")
			y.free("one-1")
			if err := waittest.Receive(t, over, "the end of the run"); err == nil || !strings.Contains(err.Error(), "route 2: "+name) {
				t.Error(err)
			}
		})
	}
}

// A project whose turn ends before it has a router does not hold the jobs that count the open requests.
func TestSideBySideAProjectWithoutAFolder(t *testing.T) {
	y := newYard(t, yardFile(nil, "limits: { open_requests: 2 }\n", "one", "two"), "one", "two")
	c, err := y.load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(y.data, c.Folder(1)), nil, 0o600); err != nil { // a file in its place
		t.Fatal(err)
	}
	y.ticket("one", "one-1")
	y.ticket("two", "two-1")
	y.watch(time.Hour)
	y.starts("one-1", "although the other project has no folder")
	y.nothing("in the project without a folder")
}

func TestSideBySideOneBreaker(t *testing.T) {
	names := []string{"one", "two", "three"}
	y := newYard(t, yardFile(nil, trips, names...), names...)
	y.fails()
	for _, name := range names {
		y.tickets(name, 2)
	}
	y.watch(tick)
	y.logged("breaker.paused", "")
	y.nothing("during the pause")
	waited(t, y.data)
	first := y.begins(1, "of the trial")[0]
	y.nothing("in any project during the trial")
	y.free(first)
	if detail := y.logged("breaker.trial.ended", ""); !strings.Contains(detail, `"wait_minutes":30`) || !strings.Contains(detail, `"job":"`+first+`"`) {
		t.Error("the failed trial does not double the wait:", detail)
	}
	y.nothing("in any project after the failed trial")
	if got := y.total(); got != 1 {
		t.Error(got, "jobs worked at the same time, want 1")
	}
}

// The failures of all projects count together, and a job that works goes on.
func TestSideBySideFailuresOfAllProjects(t *testing.T) {
	y := newYard(t, yardFile(nil, trips, "one", "two"), "one", "two")
	y.tickets("one", 2)
	y.ticket("two", "two-1")
	y.watch(tick)
	y.begins(3, "of the first three")
	y.free("one-1")
	y.logged("job.failed", "one-1")
	y.free("two-1") // the second failure, in another project
	y.logged("breaker.paused", "")
	y.nothing("during the pause")
	if y.now("one") != 1 {
		t.Error("the pause ended the running job")
	}
}

// Until each project had its first look, the others leave a place for it.
func TestSideBySideHoldsAPlace(t *testing.T) {
	s, gates, _ := rail(t, yardFile(nil, "limits: { parallel: 3, usd_per_day: none }\n", "one", "two", "three"))
	in := func(g *gate, ticket string) bool { ok, _ := g.tryFor(ticket); return ok }
	s.lanes[1].held, s.lanes[2].held = true, true
	if !in(gates[0], "1") || in(gates[0], "2") {
		t.Error("the first project does not leave the two places of the others")
	}
	s.polled(s.lanes[1], 0, nil) // it has no ticket
	if !in(gates[0], "2") || in(gates[0], "3") {
		t.Error("the place of a project without tickets is not free, or the last one is")
	}
	s.polled(s.lanes[2], 1, nil) // its ticket is on the way to the gate
	if in(gates[0], "3") || !in(gates[2], "4") || s.lanes[2].jobs(3) != 1 {
		t.Error("the place is not kept until the ticket comes")
	}
	// With the same number of jobs, the project that waits the longest goes first.
	gates[0].leaveFor(t.Context(), "1")
	gates[0].leaveFor(t.Context(), "2")
	gates[2].leaveFor(t.Context(), "4")
	for g := range slices.Values(gates) {
		defer g.want("x")()
	}
	if in(gates[2], "5") || in(gates[0], "5") || !in(gates[1], "5") || in(gates[2], "6") || !in(gates[0], "6") || !in(gates[2], "6") {
		t.Error("the places do not go round")
	}
}

// A replay takes a place that no project wants, and gives it back.
func TestSideBySideLearnGivesItsPlaceBack(t *testing.T) {
	s, gates, _ := rail(t, yardFile(nil, "limits: { parallel: 2, usd_per_day: none }\n", "one", "two"))
	room := &spareRoom{}
	s.spare = room
	room.beside(s)
	s.lanes[1].held = true
	s.since = time.Time{}
	if _, _, ok := room.try(t.Context()); ok {
		t.Error("a replay starts before every project had its first look")
	}
	s.polled(s.lanes[1], 0, nil)
	held, free, ok := room.try(t.Context())
	if !ok {
		t.Fatal("a replay gets no free place")
	}
	if !gates[0].enterFor(t.Context(), "1") || held.Err() != nil {
		t.Fatal("control: with two places, the first ticket and the replay both work")
	}
	in := make(chan bool, 1)
	go func() { in <- gates[1].enterFor(t.Context(), "2") }()
	waittest.Receive(t, held.Done(), "the end of the replay")
	waittest.Never(t, in, 30*time.Millisecond, "a start before the replay has left its place")
	free()
	if !waittest.Receive(t, in, "the place of the replay") {
		t.Error("the ticket does not start")
	}
	if _, _, ok := room.try(t.Context()); ok {
		t.Error("a replay starts although all places are taken")
	}
}

// One loop that hangs must not hide behind the others.
func TestSideBySideSignsOfLife(t *testing.T) {
	_, file, _ := under(t, yardFile(nil, "", "one", "two"))
	c := loaded(t, file)
	synctest.Test(t, func(t *testing.T) {
		n := 0
		ctx := signing(t.Context(), func() error { n++; return nil })
		s := newSide(&running{c: c}, c, nil, nil)
		one, two := s.signing(ctx, s.lanes[0]), s.signing(ctx, s.lanes[1])
		minutes := func(many int, loops ...context.Context) (signs int) {
			was := n
			for range many {
				time.Sleep(time.Minute)
				for _, l := range loops {
					sign(l)
				}
			}
			return n - was
		}
		if got := minutes(10, one, two); got != 10 {
			t.Error(got, "signs in ten minutes in which both work, want 10")
		}
		if got := minutes(30, one); got > 5 {
			t.Error(got, "signs while the second loop hangs")
		}
		if minutes(1, two); minutes(5, one, two) != 5 {
			t.Error("no signs after it goes on")
		}
		s.end(ctx, s.lanes[1], nil)
		if got := minutes(30, one); got != 30 {
			t.Error(got, "signs in thirty minutes after the turn of the second project, want 30")
		}
	})
}

// The projects of a round stay as they are, so a round with a new one in the file must come to its end.
func TestSideBySideANewProjectEndsTheRound(t *testing.T) {
	y := newYard(t, yardFile(nil, "", "one", "two"), "one", "two", "three")
	y.ticket("one", "one-1")
	y.ticket("three", "three-1")
	y.watch(tick)
	y.starts("one-1", "first")
	file := filepath.Join(y.dir, "factory.yaml")
	old, err := y.load()
	if err != nil {
		t.Fatal(err)
	}
	was, _ := os.ReadFile(file)
	url := old.Connections["forge"].URL
	text := strings.Replace(yardFile(nil, "", "one", "two", "three"), "http://127.0.0.1:1", url, 1)
	if len(was) == 0 || url == "" {
		t.Fatal("the settings have another form")
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	y.ticket("one", "one-2")
	y.nothing("after the change, while a job works")
	y.free("one-1")
	for want := map[string]bool{"one-2": true, "three-1": true}; len(want) > 0; {
		delete(want, y.begins(1, "in the next round")[0])
	}
}

// lateIntake is a tracker during whose look something else happens.
type lateIntake struct {
	ports.Intake
	during func()
}

func (l lateIntake) Again() error { l.during(); return nil }

// The settings can change while a turn looks for tickets. What this look found waits for the next round then.
func TestSideBySideSettingsChangeDuringALook(t *testing.T) {
	s, gates, file := rail(t, yardFile(nil, "", "one", "two"))
	change := func() {}
	look := s.joins(gates[0], lateIntake{during: func() { change() }})
	if !look(true) {
		t.Fatal("control: new tickets do not join a round with the settings of now")
	}
	change = func() {
		if err := os.WriteFile(file, []byte(yardFile(nil, "", "one", "two", "three")), 0o600); err != nil {
			t.Error(err)
		}
	}
	if look(true) {
		t.Error("a ticket joins the round although another project came before it")
	}
}

func TestStaleSettings(t *testing.T) {
	own := map[string]string{}
	now, file, _ := under(t, yardFile(own, "", "one", "two"))
	put := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []struct {
		text  string
		stale bool
	}{
		{yardFile(nil, "", "one", "two"), false},
		{yardFile(nil, "limits: { parallel: 9 }\n", "one", "two"), false},
		{yardFile(map[string]string{"one": "    parallel: 2\n    recover: 1\n"}, "", "one", "two"), false},
		{yardFile(map[string]string{"one": "    hold_overlap: true\n"}, "", "one", "two"), true},
		{yardFile(nil, "", "one"), true},
		{strings.Replace(yardFile(nil, "", "one", "two"), "path: ./one", "path: ./other", 1), true},
		{yardFile(nil, "  breaker: { on: true }\n", "one", "two"), true},
		{"routes: [", false},
	} {
		if put(x.text); now.stale() != x.stale {
			t.Errorf("stale is %v for\n%s", !x.stale, x.text)
		}
	}
}
