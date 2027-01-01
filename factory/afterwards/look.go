package afterwards

import (
	"cmp"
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
	"syscall"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/reserve"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/internal/domain"
)

// Followed is the record "request.state": what the forge says about a request. It is written when
// something in it changed.
type Followed struct {
	Repo     string    `json:"repo"`
	URL      string    `json:"url"`
	State    string    `json:"state"`        // open, merged, closed
	CI       string    `json:"ci,omitempty"` // only while it is open, like the next two
	Conflict bool      `json:"conflict,omitempty"`
	Approved int       `json:"approved,omitempty"` // how many people approved this commit
	MergedAt time.Time `json:"merged_at,omitzero"`
	MergedBy string    `json:"merged_by,omitempty"`
	Reverts  bool      `json:"reverts,omitempty"` // it takes the change of the job back
}

// Asked says when a server was asked, and what went wrong. It is not in the audit log, because an
// answer without news is no event.
type Asked struct {
	At      time.Time `json:"at"`
	Problem string    `json:"problem,omitempty"`
	Commit  string    `json:"commit,omitempty"` // the newest one of a target branch, whose checks passed at that time
}

// lastHealthy says which revision of the job Argo CD last called healthy and synced. It reads the log
// again, because the watch may just have added one.
func (s Session) lastHealthy(key string) (string, error) {
	recs, err := s.log.Records()
	if err != nil {
		return "", err
	}
	for _, r := range slices.Backward(recs) {
		var d release
		if r.Job == key && r.Action == healthyAction && json.Unmarshal(r.Detail, &d) == nil && d.Revision != "" {
			return "last healthy revision of " + key + ": " + d.Revision, nil
		}
	}
	return "no healthy revision is known for " + key, nil
}

func askedFile(data string) string { return filepath.Join(data, "asked.json") }

// AskedOf returns the last question about each request, by its address, and about each ticket, by
// the name of its job.
func AskedOf(data string) map[string]Asked {
	out := map[string]Asked{}
	if b, err := os.ReadFile(askedFile(data)); err == nil && json.Unmarshal(b, &out) != nil {
		return map[string]Asked{}
	}
	return out
}

// Options of a look.
type Options struct {
	Job   string        // only this one, and a request that was closed is asked about too
	Age   time.Duration // an answer that is younger is good enough
	Merge bool          // also merge where auto is unlocked
}

// Look asks the forge once about each request that is not merged or closed yet, records what
// changed, and closes or opens the ticket behind it, or says there what is left of it. Several processes may call it at any time.
func Look(ctx context.Context, e command.Env, o Options) error {
	if !e.Config.Feature("audit").On {
		return nil // nobody knows what was opened
	}
	if o.Merge {
		e.Config, o.Merge = settled(e)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	free, err := alone(ctx, e.Data)
	if err != nil {
		return err
	}
	defer free()
	s, err := Open(e)
	if err != nil {
		return err
	}
	l := &look{Session: s, Options: o, asked: AskedOf(e.Data), forges: map[int]*remembering{}}
	errs := []error{s.fall()}
	if o.Job == "" && e.Config.Feature("gates").On && slices.ContainsFunc(e.Config.Routes, trusting) {
		if o.Merge {
			errs = append(errs, l.unlock(ctx))
		}
		_, err := l.sweep(ctx, o.Merge)
		errs = append(errs, err)
	}
	recs, err := s.log.Records()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	keys, all := gather(recs)
	l.all, l.repairs = all, map[string]bool{}
	for _, f := range all {
		for _, m := range f.main {
			l.repairs[m.URL] = m.URL != ""
		}
	}
	known := map[string]Asked{}
	for name, a := range l.asked {
		if a.Commit != "" {
			known[name] = a
		}
	}
	for key, f := range all {
		if !f.stuck() {
			continue
		}
		if (o.Job == "" || o.Job == key) && ctx.Err() == nil && !l.fresh(key) {
			if err := l.stopped(ctx, key, f); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", key, err))
			}
		}
		if a, ok := l.asked[key]; ok {
			known[key] = a
		}
	}
	for _, key := range keys {
		if f := all[key]; (o.Job == "" || o.Job == key) && ctx.Err() == nil {
			if err := l.job(ctx, recs, key, f); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", key, err)) // the others still get their turn
			}
		}
		for _, name := range append(all[key].addresses(), key) {
			for _, name := range []string{name, checksOf(name)} {
				if a, ok := l.asked[name]; ok {
					known[name] = a
				}
			}
		}
	}
	return errors.Join(append(errs, ledger.Replace(askedFile(e.Data), known), s.pick(o.Job), l.giveBack(ctx))...)
}

// giveBack frees the tickets of this factory whose requests are merged or closed, and those that somebody closed in
// the tracker, so that another factory of the project need not wait for a sign.
func (l *look) giveBack(ctx context.Context) error {
	if !slices.ContainsFunc(l.Config.Routes, func(r config.Route) bool { return r.ReserveTickets }) {
		return nil
	}
	recs, err := l.log.Records() // again, because this look may have seen the merge
	if err != nil {
		return err
	}
	_, all := gather(recs)
	var errs []error
	for i, r := range l.Config.Routes {
		if !r.ReserveTickets {
			continue
		}
		store, err := router.Reservations(l.RouteEnv(i))
		if err != nil {
			return err
		}
		list, err := store.Mine()
		if errs = append(errs, err); len(list) == 0 {
			continue
		}
		forge, err := l.forge(i)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, repo := range r.To.Repos {
			place := router.PlaceOf(forge, repo)
			for _, st := range list {
				if st.Where != reserve.Where(place.URL) || l.Job != "" && l.Job != st.Key || ctx.Err() != nil {
					continue
				}
				over, err := l.over(ctx, forge, r, st, all[st.Key])
				if err == nil && over {
					err = store.Free(ctx, place, st.Key)
				}
				if err != nil {
					_, _, secrets := forge.Remote(repo)
					errs = append(errs, fmt.Errorf("the reservation of %s: %s", st.Key, short(err, secrets)))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// over reports whether nothing of a reserved ticket is left to do for this factory.
func (l *look) over(ctx context.Context, forge ports.Forge, r config.Route, st reserve.State, f *facts) (bool, error) {
	if f != nil && f.running {
		return false, nil
	}
	if !st.Open {
		return f != nil && f.gone, nil
	}
	if f != nil {
		if what := f.due(); (what == "close" || what == "part") && len(f.repos) > 0 && !l.untold[st.Key] {
			return false, nil // or the other factory would find the ticket as if nobody had done it
		}
		if len(f.requests) > 0 && !slices.ContainsFunc(f.requests, func(u string) bool { return f.state[u].State == "" }) {
			return !slices.ContainsFunc(f.requests, func(u string) bool { return f.state[u].State == "open" }), nil
		}
	}
	open, err := router.StillOpen(ctx, forge, r, st.Key) // the request can be from the factory before this one
	return !open && err == nil, err
}

// reserved asks, directly before a merge, whether the ticket of the request is still ours. Any error means no merge.
func (l *look) reserved(ctx context.Context, route int, forge ports.Forge, repo, id string) error {
	r := l.Config.Routes[route]
	if !r.ReserveTickets {
		return nil
	}
	store, place, key, err := l.reservation(route, forge, repo, id)
	if err != nil {
		return err
	}
	if err := store.Keep(ctx, place, key); err != nil {
		return err
	}
	return store.Opened(ctx, place, key)
}

// taken reports whether this factory knows already that another one has the ticket. It asks nobody.
func (l *look) taken(route int, forge ports.Forge, repo, id string) bool {
	if !l.Config.Routes[route].ReserveTickets {
		return false
	}
	store, place, key, err := l.reservation(route, forge, repo, id)
	if err != nil {
		return false // the merge says it
	}
	st, err := store.State(place, key)
	return err == nil && !st.Mine() && st.Seen != ""
}

// reservation finds the reservation behind a request.
func (l *look) reservation(route int, forge ports.Forge, repo, id string) (store *reserve.Store, p reserve.Place, key string, err error) {
	recs, err := l.log.Records()
	if err != nil {
		return nil, p, "", err
	}
	for _, u := range autonomy.Replay(recs, false).Units {
		if u.ID == id && strings.EqualFold(u.Repo, repo) && u.Route == autonomy.RouteID(l.Config, l.Config.Routes[route]) {
			key = u.Job
		}
	}
	if key == "" {
		return nil, p, "", errors.New("the log does not say which ticket the request belongs to, so nobody knows whether it is reserved")
	}
	store, err = router.Reservations(l.RouteEnv(route))
	return store, router.PlaceOf(forge, router.ReservedIn(l.Config.Routes[route], key, repo)), key, err
}

// pick records which merged jobs a person looks at afterwards, each once. Everything that could merge has
// merged by now, so nothing waits for it. The caller holds the lock of the look. An empty job means all.
func (s Session) pick(job string) error {
	recs, err := s.log.Records() // again, because this look may have seen the merge
	if err != nil {
		return err
	}
	var errs []error
	for _, j := range results.Due(recs, s.Config, time.Now()) {
		if job == "" || job == j.Key {
			errs = append(errs, s.Record("sample.picked", j.Key, map[string]any{"requests": j.Requests}))
		}
	}
	return errors.Join(errs...)
}

// Merge does what a look does with the levels, and nothing with the tickets. It says what it did.
func Merge(ctx context.Context, e command.Env) ([]string, error) {
	now, ok := settled(e)
	if err := control.Check(e.Data); err != nil {
		return nil, err
	} else if !ok {
		return nil, errors.New("nothing merges while the settings have a mistake")
	}
	e.Config = now
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	free, err := alone(ctx, e.Data) // two sweeps at once would each merge something
	if err != nil {
		return nil, err
	}
	defer free()
	s, err := Open(e)
	if err != nil {
		return nil, err
	}
	if err := s.fall(); err != nil {
		return nil, err
	}
	did, err := (&look{Session: s, forges: map[int]*remembering{}}).sweep(ctx, true)
	return did, errors.Join(err, s.pick(""))
}

// fall writes down where the dark has ended, before anything merges. The settings that a merge reads again
// know it already; the record is what keeps it that way when the numbers get better.
func (s Session) fall() error {
	recs, err := s.log.Records()
	if err != nil {
		return err
	}
	did, err := autonomy.Fall(s.Config, recs, s.Record, time.Now())
	for _, line := range did {
		fmt.Fprintln(os.Stderr, line)
	}
	return err
}

func (l *look) sweep(ctx context.Context, merge bool) ([]string, error) {
	return gates.Follow(ctx, l.Env, func(i int) (ports.Forge, error) {
		f, err := l.forge(i)
		if err != nil || !merge {
			return f, err
		}
		return merging{f}, nil
	}, merge)
}

// settled returns the settings with the newest switches of each project, and whether anything may merge now.
// A settings file with a mistake allows no merge: it could be the one that turns a switch off. Neither does a
// role that may not start a job.
func settled(e command.Env) (*config.Config, bool) {
	p, err := policy.Load(e.Config)
	if err != nil || !p.Authorize(ports.AuthRequest{Actor: e.Actor, Role: e.Role, Action: "start"}).Allow || control.Check(e.Data) != nil {
		return e.Config, false
	}
	if e.Load == nil {
		return e.Config, true
	}
	c, err := e.Load()
	if err != nil || len(c.Problems()) > 0 {
		return e.Config, false
	}
	return e.Config.Follow(c), true
}

// trusting reports whether a route has a level at which a machine may have a say.
func trusting(r config.Route) bool {
	b, _ := json.Marshal(r.Autonomy)
	return strings.Contains(string(b), `"shadow"`) || r.MayMerge() > 0 || r.WantsDark()
}

// ErrBusy says that another process looked at the requests for too long.
var ErrBusy = errors.New("another process looks at the requests")

// alone waits until no other process looks. Two at once would write two comments.
func alone(ctx context.Context, data string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(data, "look.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no data folder %s: %w", data, err)
	} else if err != nil {
		return nil, err
	}
	for syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("%w: %w", ErrBusy, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return func() { f.Close() }, nil
}

// late counts the questions of this look that a connection did not answer in time. After the first one, which can
// take minutes, the next has soon. After the second one it is the forge and not a request, and nobody asks any more.
type late struct {
	times int
	err   error
}

const soon = 20 * time.Second

// remembering asks its forge once about each request.
type remembering struct {
	ports.Forge
	got  map[string]remembered
	down bool                                             // it gave no answer about the checks of a commit
	late *late                                            // shared by all routes of the connection
	may  func() error                                     // directly before a merge
	off  func(repo, id string) error                      // the same for a lock, which another process can write during a sweep
	ours func(ctx context.Context, repo, id string) error // the same for the reservation of the ticket, as the last one
	lost func(repo, id string) bool                       // the log knows already that it is not ours
}

type remembered struct {
	state ports.RequestState
	err   error
}

func (r *remembering) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	a, ok := r.got[repo+" "+id]
	if !ok && r.late.times > 1 {
		return a.state, fmt.Errorf("not asked in this look, because %w", r.late.err)
	}
	if !ok {
		if r.late.times > 0 {
			short, cancel := context.WithTimeout(ctx, soon)
			defer cancel()
			ctx = short
		}
		a.state, a.err = r.Forge.State(ctx, repo, id)
		var slow interface{ Timeout() bool }
		if errors.As(a.err, &slow) && slow.Timeout() {
			a.err = fmt.Errorf("the forge did not answer: %w", a.err)
			r.late.times, r.late.err = r.late.times+1, a.err
		}
		if a.state.State == "merged" || a.state.State == "closed" {
			a.err = nil // whatever could not be read, for example the CI, does not matter any more
		}
		r.got[repo+" "+id] = a
	}
	return a.state, a.err
}

// Unwrap gives the forge itself to whoever needs an answer of this moment.
func (r *remembering) Unwrap() ports.Forge { return r.Forge }

func (r *remembering) Merge(ctx context.Context, repo, id, head string) error {
	if err := cmp.Or(r.may(), r.off(repo, id)); err != nil {
		return ports.NotAsked(err)
	}
	if err := r.ours(ctx, repo, id); err != nil {
		_, _, secrets := r.Remote(repo)
		return ports.NotAsked(errors.New(short(err, secrets)))
	}
	delete(r.got, repo+" "+id)
	if err := r.Forge.Merge(ctx, repo, id, head); err != nil {
		return err
	}
	_, _ = r.State(ctx, repo, id) // it stays in got, so the look after this sweep does not count the answer from before
	return nil
}

// merging is the forge of a sweep that merges. When nothing may merge any more, it does not say what the CI
// did. So the sweep passes over the request, and a stop does not count as a refusal by the forge.
type merging struct{ *remembering }

func (m merging) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	st, err := m.remembering.State(ctx, repo, id)
	if st.State == "open" && (m.may() != nil || m.lost(repo, id)) {
		st.CI = ""
	}
	return st, err
}

type look struct {
	Session
	Options
	asked  map[string]Asked
	forges map[int]*remembering

	all     map[string]*facts // by job
	repairs map[string]bool   // the addresses of the tickets that repair a target branch
	untold  map[string]bool   // by job: no tracker takes the end of its ticket
}

func (l *look) forge(route int) (*remembering, error) {
	if l.forges[route] == nil {
		f, err := router.Forge(l.RouteEnv(route))
		if err != nil {
			return nil, err
		}
		shared := &late{}
		for i, o := range l.forges {
			if l.Config.Routes[i].To.Connection == l.Config.Routes[route].To.Connection {
				shared = o.late
			}
		}
		l.forges[route] = &remembering{Forge: f, got: map[string]remembered{}, late: shared, may: func() error {
			now, ok := settled(l.Env)
			if err := control.Check(l.Data); err != nil { // the last question before the merge
				return err
			}
			if ok && l.Config.Routes[route].Dark && !now.Routes[route].Dark { // write it down, or a better number brings it back
				s := l.Session
				s.Config = now
				if err := s.fall(); err != nil {
					return err
				}
			}
			if !ok || !now.Routes[route].SameSwitches(l.Config.Routes[route]) || len(now.ExtraProtected) != len(l.Config.ExtraProtected) {
				return errors.New("the settings changed a moment ago")
			}
			return nil
		}, off: func(repo, id string) error {
			if l.Config.Routes[route].MayMerge() < 2 {
				return nil
			}
			recs, err := l.log.Records()
			if err != nil {
				return err
			}
			state, here := autonomy.Replay(recs, false), l.Config.Routes[route]
			u := &autonomy.Unit{} // one that the log does not know repairs nothing
			for _, x := range state.Units {
				if x.ID == id && strings.EqualFold(x.Repo, repo) && x.Route == autonomy.RouteID(l.Config, here) {
					u = x
				}
			}
			if off := state.Holds(l.Config, here, u); off != nil {
				return errors.New("merging without a person was turned off a moment ago: " + off.Why)
			}
			return nil
		}, ours: func(ctx context.Context, repo, id string) error { return l.reserved(ctx, route, f, repo, id) },
			lost: func(repo, id string) bool { return l.taken(route, f, repo, id) }}
	}
	return l.forges[route], nil
}

// facts is what the log says about a job that reached a request.
type facts struct {
	requests []string
	reverts  []request
	state    map[string]Followed
	after    map[string]Seen   // the last look at the target branch, by repo
	main     map[string]Mended // the last step to repair it, by repo
	ended    time.Time         // the last run of the job
	ticket   contract.Ticket
	repos    []string // that the plan changes
	scope    string   // what the plan does
	left     string   // what the plan leaves of the ticket; empty: nothing
	closed   bool
	parted   bool // the ticket says what is left of it, and stays open
	kept     bool // the ticket is left alone for good
	again    bool // the last run of the job began after the merge, so a person had put the ticket back
	opened   bool
	failed   string // the last refusal of the tracker
	halted   bool   // the last run stopped, and the log knows no end of the ticket since
	running  bool   // a run began, and the log knows no end of it
	newer    bool   // a run began or ended after the one that ended with the requests
	gone     bool   // somebody closed the ticket, and no run began since
}

// stuck reports whether the job stopped without a request, so that only its ticket can say whether
// anybody still wants it. After a month nobody is asked any more.
func (f *facts) stuck() bool {
	return f.halted && len(f.requests) == 0 && f.ticket.Key != "" && time.Since(f.ended) < 30*24*time.Hour
}

func (f *facts) addresses() []string {
	out := slices.Clone(f.requests)
	for _, r := range f.reverts {
		out = append(out, r.url)
	}
	return out
}

// merged returns the requests that the log knows as merged.
func (f *facts) merged() (out []request) {
	for _, u := range f.requests {
		if s := f.state[u]; s.State == "merged" {
			out = append(out, request{repo: s.Repo, id: path.Base(u), url: u})
		}
	}
	return out
}

func gather(recs []audit.Record) (keys []string, all map[string]*facts) {
	all = map[string]*facts{}
	for _, r := range recs {
		f := all[r.Job]
		if f == nil {
			f = &facts{state: map[string]Followed{}, after: map[string]Seen{}, main: map[string]Mended{}}
			all[r.Job] = f
		}
		var d struct {
			Plan    contract.Plan
			Ticket  contract.Ticket
			Result  struct{ Requests []string }
			Reverts []Reverted
			Reason  string
		}
		switch {
		case r.Action == "request.state":
			var s Followed
			if json.Unmarshal(r.Detail, &s) == nil {
				f.state[s.URL] = s
			}
		case strings.HasPrefix(r.Action, "after."):
			f.saw(r.Detail, strings.TrimPrefix(r.Action, "after."))
		case strings.HasPrefix(r.Action, "main."):
			var m Mended
			if json.Unmarshal(r.Detail, &m) == nil {
				m.state = strings.TrimPrefix(r.Action, "main.")
				m.at, _ = time.Parse(time.RFC3339Nano, r.At)
				f.main[m.Repo] = m
			}
		case json.Unmarshal(r.Detail, &d) != nil:
		case strings.HasPrefix(r.Action, "job."):
			f.ended, _ = time.Parse(time.RFC3339Nano, r.At)
			f.halted = r.Action == "job.failed" || r.Action == "job.refused"
			f.running, f.newer = false, len(d.Result.Requests) == 0
			if len(d.Result.Requests) == 0 {
				continue
			}
			if f.requests == nil {
				keys = append(keys, r.Job)
			}
			f.requests = d.Result.Requests
			f.again = !slices.ContainsFunc(f.requests, func(u string) bool { return f.state[u].State != "merged" })
		case r.Action == "plan":
			f.ticket, f.repos, f.scope, f.left = d.Ticket, nil, d.Plan.Scope, d.Plan.Remaining
			for _, c := range d.Plan.Changes {
				f.repos = append(f.repos, c.Repo)
			}
		case r.Action == "revert":
			for _, x := range d.Reverts {
				if x.URL != "" && !slices.ContainsFunc(f.reverts, func(q request) bool { return q.url == x.URL }) {
					f.reverts = append(f.reverts, request{repo: x.Repo, id: path.Base(x.URL), url: x.URL})
				}
			}
		case r.Action == "gate.start":
			f.halted, f.running, f.newer, f.gone = false, true, true, false
		case r.Action == "ticket.gone":
			f.halted, f.gone = false, true
		case r.Action == "ticket.closed":
			f.closed, f.failed = true, ""
		case r.Action == "ticket.parted":
			f.parted, f.failed = true, ""
		case r.Action == "ticket.opened":
			f.opened, f.failed = true, ""
		case r.Action == "ticket.kept":
			f.kept = true
		case r.Action == "ticket.failed":
			f.failed = d.Reason
		}
	}
	return keys, all
}

// back returns the reverts that are merged.
func (f *facts) back() (urls []string) {
	for _, r := range f.reverts {
		if f.state[r.url].State == "merged" {
			urls = append(urls, r.url)
		}
	}
	return urls
}

// due says what the ticket of the job needs now: "close", "part" when the plan did only a part of it, "open" or nothing.
func (f *facts) due() string {
	switch back := f.back(); {
	case f.kept || f.opened || f.parted:
		return ""
	case f.closed && len(back) > 0:
		return "open"
	case f.closed || len(back) > 0 || len(f.requests) < len(f.repos):
		return "" // done already, not true any more, or a part of the work has no request
	}
	for _, u := range f.requests {
		if f.state[u].State != "merged" {
			return ""
		}
	}
	if f.left != "" {
		return "part"
	}
	return "close"
}

func (l *look) job(ctx context.Context, recs []audit.Record, key string, f *facts) error {
	ask := func(url string) bool {
		s := f.state[url].State
		return s != "merged" && (s != "closed" || l.Job != "")
	}
	pending := slices.DeleteFunc(f.addresses(), func(u string) bool { return !ask(u) })
	if len(pending) == 0 && f.due() == "" && len(l.landed(f, f.merged())) == 0 {
		return nil
	}
	trouble := func(err error) {
		for _, u := range pending {
			l.asked[u] = Asked{At: l.asked[u].At, Problem: short(err, nil)} // nobody was asked, so the old time stays
		}
	}
	j, err := findJob(l.Config, recs, key)
	if err != nil { // its project is gone, which the page of the job says and every run need not
		trouble(err)
		return nil
	}
	forge, err := l.forge(j.route)
	if err != nil {
		trouble(err)
		return err
	}
	var errs []error
	for i, q := range append(slices.Clone(j.requests), f.reverts...) {
		if ask(q.url) {
			errs = append(errs, l.request(ctx, forge, key, q, f, i >= len(j.requests)))
		}
	}
	if what := f.due(); what != "" && !l.fresh(key) {
		errs = append(errs, l.ticket(ctx, key, what, f))
	}
	return errors.Join(append(errs, l.afterChecks(ctx, j.route, forge, key, j.requests, f))...)
}

// fresh says that an answer is young enough. One from the future comes from a clock that was wrong.
func (l *look) fresh(name string) bool {
	age := time.Since(l.asked[name].At)
	return age >= 0 && age < l.Age
}

func (l *look) request(ctx context.Context, forge *remembering, key string, q request, f *facts, reverts bool) error {
	if _, known := forge.got[q.repo+" "+q.id]; !known && l.fresh(q.url) {
		return nil
	}
	s, err := forge.State(ctx, q.repo, q.id)
	if err != nil {
		_, _, secrets := forge.Remote(q.repo)
		l.asked[q.url] = Asked{At: l.asked[q.url].At, Problem: short(err, secrets)}
	}
	if s.State == "" {
		return err
	}
	l.asked[q.url] = Asked{At: time.Now().UTC(), Problem: l.asked[q.url].Problem}
	old := f.state[q.url]
	now := Followed{Repo: q.repo, URL: q.url, State: s.State, Reverts: reverts}
	switch {
	case s.State == "merged":
		now.MergedAt, now.MergedBy = s.MergedAt.UTC(), s.MergedBy
	case s.State == "open" && err != nil:
		now.CI, now.Approved, now.Conflict = old.CI, old.Approved, s.Conflict
	case s.State == "open":
		now.CI, now.Approved, now.Conflict = s.CI, len(s.Approvals), s.Conflict
	}
	if err == nil {
		l.asked[q.url] = Asked{At: l.asked[q.url].At}
	}
	if now != old {
		if err := l.Record("request.state", key, now); err != nil {
			return err
		}
		f.state[q.url] = now
	}
	return err
}

// settle is how long the orchestrator may need to move the ticket on after the job. Until then a
// ticket in another status was not moved by a person.
var settle = 10 * time.Minute

// ticket closes the ticket of the job, says what is left of it or opens it again. Every end is one record. A tracker that does
// not answer, or refuses, is asked again by the next look.
func (l *look) ticket(ctx context.Context, key, what string, f *facts) error {
	e := ports.Ended{Ticket: f.ticket}
	settling := time.Since(f.ended) < settle // asked once, or a ticket could be kept because this ends half way
	var links []string
	if what != "open" {
		recs, err := l.log.Records() // again, because a run may have begun while the forge was asked
		if err != nil {
			return err
		}
		_, all := gather(recs)
		now := all[key]
		if now == nil || now.running || !now.ended.Equal(f.ended) {
			return nil // a run is at work or has just ended, so the next look decides
		}
		e.Newest = !now.newer && !settling // the orchestrator may be about to move the ticket
		links = f.requests
		for _, u := range links {
			if at := f.state[u].MergedAt; at.After(e.Since) {
				e.Since = at
			}
		}
		e.Moved = f.ended.Add(time.Minute)
		if e.Since.IsZero() { // the forge does not say it
			e.Since = f.ended
		}
		e.Comment = fmt.Sprintf("%s: every request for this ticket is merged, so job %s is done.", proofmill.Name, key)
		if what == "part" {
			e.Comment = fmt.Sprintf("%s: job %s did a part of this ticket and every request for it is merged. The ticket stays open.\n\nDone: %s\n\nLeft: %s\n\nThe factory does not go on by itself. Write a ticket of its own for what is left, and close this one.",
				proofmill.Name, key, inert(f.scope), inert(f.left))
		}
	} else {
		links = f.back()
		e.Comment = fmt.Sprintf("%s: the change of job %s was taken back, so this ticket is open again.", proofmill.Name, key)
	}
	e.Comment += "\n\n" + strings.Join(links, "\n")
	kept, secrets, err := "", []string(nil), error(nil)
	if f.ticket.Key != key {
		kept = "the log does not hold the text of the ticket, so nobody can tell whether it changed"
	} else if f.again && what != "open" {
		kept = "somebody gave the ticket to the factory again after the merge"
	} else {
		var asked bool
		if asked, kept, secrets, err = l.tell(ctx, what, e, f); !asked {
			if l.untold == nil {
				l.untold = map[string]bool{}
			}
			l.untold[key] = true
			return nil // it is switched off, or the tickets are files
		}
	}
	l.asked[key] = Asked{At: time.Now().UTC()}
	detail := map[string]any{"url": f.ticket.URL, "requests": links}
	if what == "part" {
		detail["remaining"] = f.left
	}
	if err != nil {
		reason := short(err, secrets)
		l.asked[key] = Asked{At: time.Now().UTC(), Problem: reason}
		var t *domain.TrackerError
		refused := errors.As(err, &t) && slices.Contains([]domain.TrackerErrorKind{domain.ErrTrackerAuth, domain.ErrTrackerPayload, domain.ErrTrackerNotFound}, t.Kind)
		if reason = "cannot " + map[string]string{"close": "close", "part": "say what is left on", "open": "open"}[what] + " the ticket: " + reason; refused && f.failed != reason {
			detail["reason"] = reason
			return errors.Join(err, l.Record("ticket.failed", key, detail))
		}
		return err
	}
	if kept != "" {
		if settling {
			return nil
		}
		if strings.HasPrefix(kept, withheld) { // it is a part of the comment
			delete(detail, "remaining")
		}
		detail["reason"] = kept
		return l.Record("ticket.kept", key, detail)
	}
	return l.Record(map[string]string{"close": "ticket.closed", "part": "ticket.parted", "open": "ticket.opened"}[what], key, detail)
}

// stopped asks the tracker about the ticket of a job that stopped. When somebody closed it, nobody has
// to do anything for the job any more.
func (l *look) stopped(ctx context.Context, key string, f *facts) error {
	for _, i := range l.sources(f) {
		conn := l.Config.Tracker(l.Config.Routes[i])
		if conn.Type == "file" {
			continue
		}
		in, _, err := ports.One[ports.Intake](l.RouteEnv(i), "intake")
		w, can := in.(ports.Watcher)
		if err == nil && !can { // an external program
			continue
		}
		closed := false
		if err == nil {
			closed, err = w.Closed(ctx, f.ticket)
		}
		if errors.Is(err, ports.ErrOtherTicket) {
			continue
		}
		if err != nil {
			token, _ := config.Secret(conn.Token)
			l.asked[key] = Asked{At: l.asked[key].At, Problem: short(err, []string{token})}
			return err
		}
		l.asked[key] = Asked{At: time.Now().UTC()}
		if !closed {
			return nil
		}
		return l.Record("ticket.gone", key, map[string]any{"url": f.ticket.URL, "reason": "somebody closed the ticket"})
	}
	return nil
}

// sources returns the routes that the ticket of the job can come from. Two can lead to the same repos,
// so the one whose labels the ticket had comes first, and the address of the ticket decides.
func (l *look) sources(f *facts) []int {
	var routes []int
	for i, r := range l.Config.Routes {
		if !slices.ContainsFunc(f.repos, func(repo string) bool { return !slices.Contains(r.To.Repos, repo) }) {
			routes = append(routes, i)
		}
	}
	other := func(i int) int { // labels of the route that the ticket did not have
		return len(slices.DeleteFunc(slices.Clone(l.Config.Routes[i].From.Labels), func(want string) bool {
			return slices.ContainsFunc(f.ticket.Labels, func(have string) bool { return strings.EqualFold(have, want) })
		}))
	}
	slices.SortStableFunc(routes, func(a, b int) int { return min(other(a), 1) - min(other(b), 1) })
	return routes
}

// withheld begins the reason of a comment that gitleaks does not let through.
const withheld = "gitleaks finds a secret in the comment, so it was not sent: "

// tell gives the work to the tracker that the ticket came from. asked is false when no route may close
// this ticket.
func (l *look) tell(ctx context.Context, what string, e ports.Ended, f *facts) (asked bool, kept string, secrets []string, err error) {
	off := map[string]bool{} // places of tickets whose best route leaves them alone
	for _, i := range l.sources(f) {
		r := l.Config.Routes[i]
		conn := l.Config.Tracker(r)
		place := r.From.Connection + "\x00" + conn.Path
		if off[place] || conn.Type == "file" {
			continue
		}
		if !r.Closes() {
			off[place] = true
			continue
		}
		in, _, bad := ports.One[ports.Intake](l.RouteEnv(i), "intake")
		c, can := in.(ports.Closer)
		p, parts := in.(ports.Parter)
		if what == "part" {
			can = parts
		}
		if bad == nil && !can { // an external program
			continue
		}
		asked = true
		if bad == nil {
			bad = outgoing.New(l.RouteEnv(i), nil).Texts(ctx, outgoing.Target{}, outgoing.Text{What: "the comment on the ticket", Text: e.Comment})
			if found := outgoing.Is(bad); found != nil { // the next look would write the same
				return true, withheld + found.List(), nil, nil
			}
		}
		if bad == nil {
			switch what {
			case "close":
				kept, bad = c.Close(ctx, e)
			case "part":
				kept, bad = p.Part(ctx, e)
			default:
				kept, bad = c.Reopen(ctx, e)
			}
		}
		if !errors.Is(bad, ports.ErrOtherTicket) {
			token, _ := config.Secret(conn.Token)
			return true, kept, []string{token}, bad
		}
		kept = bad.Error()
	}
	return asked, kept, nil, nil
}

// inert makes text of a plan fit for a comment.
func inert(s string) string { return router.Inert(oneLine(router.Visible(s))) }

// short makes an error fit for the log and the panel.
func short(err error, secrets []string) string {
	text := oneLine(router.Visible(err.Error()))
	if kind := patch.FindSecret([]byte(text), secrets); kind != "" {
		return "[text withheld: it contains a " + kind + "]"
	}
	if len(text) > 300 {
		text = strings.ToValidUTF8(text[:300], "") + " [cut]"
	}
	return text
}
