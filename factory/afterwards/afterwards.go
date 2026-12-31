// Package afterwards watches a merged change and drafts a revert (feature 9). It also holds
// `proofmill undo`, which drafts the same reverts because a person asks.
package afterwards

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	_ "github.com/itumor/proofmill/factory/engine" // linked in here, because factory/all imports this package
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/provider"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/scratch"
)

// Watcher looks at a merged commit (port after_merge). The revert is not a part of it: the router
// makes that patch itself, so an external watcher can say "broken" and cannot write code.
type Watcher interface {
	Watch(ctx context.Context, in WatchIn) (WatchOut, error)
}

type WatchIn struct {
	Repo    string   `json:"repo"`
	Commit  string   `json:"commit"`
	Targets []Target `json:"targets"`

	Merged time.Time `json:"-"`
	Job    string    `json:"-"` // for the audit log
}

type Target struct {
	Kind   string `json:"kind"` // pipeline, http, argocd, terraform_state
	Ref    string `json:"ref"`
	Expect string `json:"expect,omitempty"` // only for http: text that must appear in the answer
}

type WatchOut struct {
	State   string   `json:"state"` // pending, healthy, broken
	Signals []Signal `json:"signals"`
}

type Signal struct {
	Kind   string `json:"kind"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func init() {
	ports.Register("after_merge", "builtin", newBuiltin)
	ports.Register("after_merge", "exec", func(e ports.Env) (Watcher, error) {
		p, err := provider.New(e)
		return external{p}, err
	})
	command.All["after-merge"] = command.Command{Help: "look at merged jobs once, draft a revert when one broke [job]", Run: watchAll}
	command.All["undo"] = command.Command{Help: "draft a revert of every merged request of a job; --practised for a planned exercise <job>", Run: undo}
	command.All["incidents"] = command.Command{Help: "ask the alert source once and print the alerts that fire now; creates no ticket", Run: incidents}
	command.All["suspects"] = command.Command{Help: "list the merges of a job before it first broke, newest first; a hint, changes nothing <job>", Run: suspects}
}

type external struct{ p *provider.Program }

func (x external) Watch(ctx context.Context, in WatchIn) (out WatchOut, err error) {
	return out, x.p.Call(ctx, "after_merge", "watch", provider.Key(in, strconv.FormatInt(time.Now().UnixNano(), 36)), in, &out)
}

// Session is what a command needs to open requests: the config, the caller and the audit log.
type Session struct {
	command.Env
	log *audit.Log
}

func Open(e command.Env) (Session, error) {
	log, err := audit.Open(filepath.Join(e.Data, "audit.jsonl"))
	return Session{e, log}, err
}

// Record writes to the audit log as the caller.
func (s Session) Record(action, job string, detail any) error {
	_, err := s.log.Append(s.Actor, action, job, detail)
	return err
}

// Watch starts the cost meter for as much work as jobs would do.
func (s Session) Watch(ctx context.Context, name string, jobs int) (context.Context, func()) {
	run := 0.0
	if jobs > 0 { // zero times no limit is not a number
		run = float64(jobs) * s.Config.Limit("usd_per_run")
	}
	return audit.Watch(ctx, s.log, s.Actor, name, run, s.Config.Limit("usd_per_day"))
}

// RouteEnv is what the providers of a route get.
func (s Session) RouteEnv(route int) ports.Env {
	return ports.Env{Config: s.Config, Route: s.Config.Routes[route], Record: s.Record,
		Data: filepath.Join(s.Data, s.Config.Folder(route))}
}

// Allowed asks the gates: "start" for a command that opens a request, "cancel" for one that only
// stops something.
func (s Session) Allowed(env ports.Env, job, action string) error {
	g, ok, err := ports.One[ports.Gates](env, "gates")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("feature gates is off")
	}
	d := g.Authorize(ports.AuthRequest{Actor: s.Actor, Role: s.Role, Action: action, Job: job})
	if err := s.Record("gate.follow_up", job, d); err != nil {
		return err
	}
	if !d.Allow {
		return errors.New("refused: " + d.Reason)
	}
	return nil
}

// revert drafts the reverts and records the result, also when it stops half way. The class of the
// job loses its trust as soon as a revert is asked for, not only after somebody merged it.
func (s Session) revert(ctx context.Context, f ports.Forge, j job, why string, practised bool) ([]Reverted, error) {
	done, err := revert(outgoing.With(ctx, outgoing.New(s.RouteEnv(j.route), nil)), f, j, why)
	if found := outgoing.Is(err); found != nil && slices.ContainsFunc(found.Findings, func(x outgoing.Finding) bool { return x.What == revertText }) {
		why = "[text withheld: gitleaks finds a secret in the text of the revert]" // the reason is a part of it
	}
	detail := map[string]any{"reverts": done, "reason": why, "practised": practised}
	if err != nil {
		var known []string
		for _, q := range j.requests {
			_, _, secrets := f.Remote(q.repo)
			known = append(known, secrets...)
		}
		detail["error"] = patch.Hide(err.Error(), known)
	}
	err = errors.Join(err, s.Record("revert", j.key, detail))
	if slices.ContainsFunc(done, func(r Reverted) bool { return r.URL != "" }) {
		err = errors.Join(err, s.distrust(j.key, practised))
	}
	return done, err
}

// broken takes the trust of the class away and drafts the revert. The first also happens when a
// person has to write the revert, or when the policy lets nobody open a request now.
func (s Session) broken(ctx context.Context, env ports.Env, f ports.Forge, j job, repo, why string) ([]Reverted, error) {
	if err := s.off(j, "broken "+repo, oneLine(why)); err != nil { // nobody needs a right to stop merges that go wrong
		return nil, err
	}
	if err := s.Allowed(env, j.key, "cancel"); err != nil {
		return nil, err
	}
	if err := s.distrust(j.key, false); err != nil {
		return nil, err
	}
	if err := s.Allowed(env, j.key, "start"); err != nil {
		return nil, err
	}
	return s.revert(ctx, f, j, why, false)
}

// off ends merging at once in the repos of the job, when a project does that there. cause and the requests
// of the job name the failure, so that a second look at the same one changes nothing.
func (s Session) off(j job, cause, why string) error {
	r := s.Config.Routes[j.route]
	if !slices.ContainsFunc(s.Config.Routes, func(o config.Route) bool {
		return (o.MayMerge() == 2 || o.WantsDark()) && autonomy.Shared(s.Config, o, r)
	}) {
		return nil
	}
	for _, q := range j.requests {
		cause += " " + q.repo + "#" + q.id
	}
	recs, err := s.log.Records()
	if err != nil {
		return err
	}
	return autonomy.TurnOff(s.Config, recs, s.Record, j.key, cause, r, why)
}

func (s Session) distrust(key string, practised bool) error {
	recs, err := s.log.Records()
	if err != nil {
		return err
	}
	for _, r := range recs {
		var d struct{ Practised bool }
		if r.Job == key && r.Action == "autonomy.revert" && json.Unmarshal(r.Detail, &d) == nil && (practised || !d.Practised) {
			return nil // a second look at the same revert; an exercise does not excuse a real one
		}
	}
	err = autonomy.Revert(recs, s.Record, key, practised)
	if errors.Is(err, autonomy.ErrNoUnit) && !practised {
		return nil // a person merged it at level propose, so there is no trust to lose
	}
	return err
}

// Origin is what a job started from.
type Origin struct {
	Commit string // of the repo before the job changed it, empty when the job is not merged
	Plan   contract.Plan
	Ticket contract.Ticket // as it was then
}

// Before says what a job started from in one of its repos.
func (s Session) Before(ctx context.Context, f ports.Forge, repo, key string) (o Origin, err error) {
	recs, err := s.log.Records()
	if err != nil {
		return o, err
	}
	for _, r := range recs {
		if r.Job == key && r.Action == "plan" {
			o = Origin{} // plan and ticket belong together
			if err := json.Unmarshal(r.Detail, &o); err != nil {
				return o, err
			}
		}
	}
	if len(o.Plan.Changes) == 0 {
		return o, audit.Missing(recs, key, "plan")
	}
	if o.Ticket.Key != key {
		return o, fmt.Errorf("the log has no ticket for job %s, for example because its text held a secret", key)
	}
	if !slices.ContainsFunc(o.Plan.Changes, func(c contract.Change) bool { return c.Repo == repo }) {
		return o, fmt.Errorf("job %s did not change %s", key, repo)
	}
	opened, err := requestsOf(recs, key)
	if err != nil || len(opened) == 0 { // it never reached a request
		return o, err
	}
	j, err := findJob(s.Config, recs, key)
	if err != nil {
		return o, err
	}
	tmp, remove, err := scratch.Dir("proofmill-before-")
	if err != nil {
		return o, err
	}
	defer remove()
	for _, q := range j.requests {
		if q.repo != repo {
			continue
		}
		m, err := locate(ctx, f, key, q, tmp)
		if errors.Is(err, ErrNotMerged) {
			return o, nil
		}
		if err != nil {
			return o, err
		}
		o.Commit, err = git(ctx, m.dir, nil, nil, "rev-parse", m.commits[len(m.commits)-1]+"^1")
		return o, err
	}
	return o, nil // its request is in another repo so far
}

// Undo drafts a revert for every merged request of a job, last merged first.
func Undo(ctx context.Context, e command.Env, key string, practised bool) ([]Reverted, error) {
	s, err := Open(e)
	if err != nil {
		return nil, err
	}
	recs, err := s.log.Records()
	if err != nil {
		return nil, err
	}
	j, err := findJob(s.Config, recs, key)
	if err != nil {
		return nil, err
	}
	env := s.RouteEnv(j.route)
	if err := s.Allowed(env, key, "start"); err != nil {
		if !practised && s.Allowed(env, key, "cancel") == nil {
			err = errors.Join(err, s.off(j, "undo", "somebody asked to take the change of "+key+" back"), s.distrust(key, false)) // the change is wrong, also while nobody may revert it
		}
		return nil, err
	}
	f, err := router.Forge(env)
	if err != nil {
		return nil, err
	}
	done, err := s.revert(ctx, f, j, "requested by "+s.Actor, practised)
	drafted := slices.ContainsFunc(done, func(r Reverted) bool { return r.URL != "" })
	if drafted && !practised {
		err = errors.Join(err, s.off(j, "undo", "the change of "+key+" is taken back: requested by "+s.Actor))
	}
	if err == nil && !drafted {
		err = fmt.Errorf("job %s has nothing to revert: %s", key, done[0].Skipped)
	}
	return done, err
}

func undo(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("undo", flag.ContinueOnError)
	practised := fs.Bool("practised", false, "a planned exercise, which counts for the autonomy of the class")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: proofmill undo [--practised] <job>")
	}
	done, err := Undo(ctx, e, fs.Arg(0), *practised)
	for _, r := range done {
		show(r)
	}
	return err
}

func show(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

// Seen is the state of one job after the merge.
type Seen struct {
	Job     string     `json:"job"`
	Repo    string     `json:"repo,omitempty"`
	State   string     `json:"state"` // not merged, not watched, pending, healthy, broken, unclear, unchecked, unknown
	Signals []Signal   `json:"signals,omitempty"`
	Reverts []Reverted `json:"reverts,omitempty"`
	Reason  string     `json:"reason,omitempty"`

	// Only without targets, when the checks of the merged commit are all that is followed.
	Commit string `json:"commit,omitempty"`
	Link   string `json:"link,omitempty"`   // to its checks
	Log    string `json:"log,omitempty"`    // the end of what failed
	Before string `json:"before,omitempty"` // the checks of the commit before: passed, failed, pending, none, unknown
}

// watchAll looks once at every job that has no final state yet. Run it from a timer.
func watchAll(ctx context.Context, e command.Env, args []string) error {
	if !e.Config.Feature("after_merge").On {
		return errors.New("feature after_merge is off")
	}
	if len(args) > 1 {
		return fmt.Errorf("after-merge looks at every job or at one, and does not know %q", args[1])
	}
	s, err := Open(e)
	if err != nil {
		return err
	}
	recs, err := s.log.Records()
	if err != nil {
		return err
	}
	final := finished(recs)
	var keys []string
	for _, r := range recs {
		var d struct{ Result struct{ Requests []string } }
		if strings.HasPrefix(r.Action, "job.") && !slices.Contains(keys, r.Job) && json.Unmarshal(r.Detail, &d) == nil && len(d.Result.Requests) > 0 {
			keys = append(keys, r.Job)
		}
	}
	if len(args) > 0 {
		keys = args[:1]
	}
	allowed := map[int]error{}
	bad := 0
	for _, key := range keys {
		j, err := findJob(s.Config, recs, key)
		if err == nil {
			if _, asked := allowed[j.route]; !asked {
				allowed[j.route] = s.Allowed(s.RouteEnv(j.route), key, "cancel")
			}
			err = allowed[j.route]
		}
		var seen []Seen
		looked := err == nil
		if looked {
			seen, err = s.watch(ctx, j, final)
		}
		if err != nil {
			seen = append(seen, Seen{Job: key, State: "unknown", Reason: err.Error()})
			bad++
		}
		for _, x := range seen {
			show(x)
		}
		if looked && len(args) > 0 {
			line, err := s.lastHealthy(key)
			if err != nil {
				return err
			}
			fmt.Println(line)
		}
	}
	if _, all := gather(recs); len(args) == 0 && slices.ContainsFunc(slices.Collect(maps.Values(all)), (*facts).stuck) {
		for i := range s.Config.Routes { // a job that stopped is in none of the loops above, and its ticket may be closed
			if _, asked := allowed[i]; !asked {
				allowed[i] = s.Allowed(s.RouteEnv(i), "", "cancel")
			}
		}
	}
	for _, refused := range allowed {
		if refused == nil { // after the loop, so that a new revert is seen too
			// Not an error of the watch: a program that serves as the forge may not know this question.
			if err := Look(ctx, e, Options{Job: strings.Join(args, "")}); err != nil {
				fmt.Fprintln(os.Stderr, "requests:", err)
			}
			break
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d jobs could not be looked at", bad, len(keys))
	}
	return ctx.Err()
}

// finished lists the jobs and repos that need no other look.
func finished(recs []audit.Record) map[string]bool {
	final := map[string]bool{}
	for _, r := range recs {
		switch r.Action {
		case "after.healthy", "after.broken":
			var d Seen
			if json.Unmarshal(r.Detail, &d) == nil {
				final[r.Job+" "+d.Repo] = true
			}
		case "revert":
			var d struct {
				Error     string
				Practised bool
				Reverts   []Reverted
			}
			if json.Unmarshal(r.Detail, &d) == nil && d.Error == "" && !d.Practised {
				for _, x := range d.Reverts {
					final[r.Job+" "+x.Repo] = final[r.Job+" "+x.Repo] || x.URL != "" // one repo may not be merged yet
				}
			}
		}
	}
	return final
}

// brokenAfter begins the reason of a revert that the factory drafts by itself.
const brokenAfter = "broken after the merge of "

func (s Session) watch(ctx context.Context, j job, final map[string]bool) ([]Seen, error) {
	env := s.RouteEnv(j.route)
	w, ok, err := ports.One[Watcher](env, "after_merge")
	if err != nil || !ok {
		return nil, err
	}
	f, err := router.Forge(env)
	if err != nil {
		return nil, err
	}
	targets, err := targetsOf(s.Config.Feature("after_merge"))
	if err != nil {
		return nil, err
	}
	tmp, remove, err := scratch.Dir("proofmill-after-")
	if err != nil {
		return nil, err
	}
	defer remove()
	var out []Seen
	for _, q := range j.requests {
		if final[j.key+" "+q.repo] {
			continue
		}
		x := Seen{Job: j.key, Repo: q.repo}
		if len(targets[q.repo]) == 0 {
			x.State, x.Reason = "not watched", "after_merge.targets has no entry for this repo, so only the checks of the merged commit are followed"
			out = append(out, x)
			continue
		}
		m, err := locate(ctx, f, j.key, q, tmp)
		if errors.Is(err, ErrNotMerged) {
			x.State = "not merged"
			out = append(out, x)
			continue
		}
		if err != nil {
			return out, err
		}
		got, err := w.Watch(ctx, WatchIn{Repo: q.repo, Commit: m.commits[0], Targets: targets[q.repo], Merged: m.at, Job: j.key})
		if err != nil {
			return out, err
		}
		x.State = got.State
		_, _, secrets := f.Remote(q.repo)
		for _, sig := range got.Signals {
			if kind := patch.FindSecret([]byte(sig.Detail), secrets); kind != "" {
				sig.Detail = "[text withheld: it contains a " + kind + "]"
			}
			if len(sig.Detail) > 2000 {
				sig.Detail = strings.ToValidUTF8(sig.Detail[:2000], "") + " [cut]"
			}
			x.Signals = append(x.Signals, sig)
		}
		if x.State == "broken" {
			why := brokenAfter + q.repo
			for _, sig := range x.Signals {
				if !sig.OK {
					why += "\n  " + sig.Kind + ": " + oneLine(sig.Detail)
				}
			}
			// The revert comes before the record: when it fails, the next look tries again.
			if x.Reverts, err = s.broken(ctx, env, f, j, q.repo, why); err != nil {
				return append(out, x), err
			}
		}
		if x.State != "pending" {
			if err := s.Record("after."+x.State, j.key, x); err != nil {
				return out, err
			}
		}
		out = append(out, x)
		if x.State == "broken" {
			break // the revert covers all repos of the job
		}
	}
	return out, nil
}

func targetsOf(f config.Feature) (map[string][]Target, error) {
	var out map[string][]Target
	b, err := json.Marshal(f.Settings["targets"])
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("after_merge.targets must map a repo to a list of kind and ref: %w", err)
	}
	return out, nil
}
