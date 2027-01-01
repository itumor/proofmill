// Package gates decides who may do what (feature 11). The default is deny.
//
// Who is behind an action is only known in the web panel, where people log in. The person at the
// terminal can read the config and its secrets, so --role there protects against mistakes only.
package gates

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

func init() {
	ports.Register("gates", "builtin", newGates)
	command.All["autonomy"] = command.Command{Help: "record shadow decisions, merge where auto is unlocked, show the state", Run: sweep}
	command.All["merge-again"] = command.Command{Help: "[CONNECTION:]REPO: let the factory merge at once again, after a merge went wrong; only for an admin", Run: again}
	command.All["second-again"] = command.Command{Help: "PROJECT CLASS: let a second review decide about a class again, after a merge went wrong; only for an admin", Run: secondAgain}
	command.All["dark-on"] = command.Command{Help: "PROJECT: let a project with mode: dark run without people, when every condition is met; only for an admin", Run: darkOn}
	config.Can["auto_now"] = true
	command.All["reverted"] = command.Command{Help: "JOB: a merged change was taken back; --practised for a planned exercise", Run: reverted}
}

type gates struct {
	env    ports.Env
	policy *policy.File
	log    string // empty: no audit log, for example in doctor
}

func newGates(e ports.Env) (ports.Gates, error) {
	g := &gates{env: e}
	var err error
	if e.Data == "" || e.Record == nil || !e.Config.Feature("audit").On {
		g.policy, err = policy.Load(e.Config)
		return g, err
	}
	g.log = audit.File(filepath.Dir(e.Data)) // Data is the folder of one route
	g.policy, err = policy.Current(e.Config, g.log, e.Record)
	return g, err
}

func (g *gates) Authorize(r ports.AuthRequest) ports.Decision { return g.policy.Authorize(r) }

// Approved lets a plan pass by rule, or looks for the approval of a person. The approval counts
// for exactly this ticket and plan, and only while the policy still allows it.
func (g *gates) Approved(_ context.Context, t contract.Ticket, p contract.Plan) (ports.Decision, error) {
	d := ports.Decision{Policy: g.policy.ID}
	atOnce := g.env.Route.Level(p.RiskClass, g.env.Config.Protected()) == "auto_now"
	if (atOnce || g.env.Route.Asks(p.RiskClass)) && g.log != "" {
		if err := g.remember(t); err != nil {
			return d, err
		}
	}
	if !g.policy.NeedsPerson(p.RiskClass) {
		d.Allow, d.Reason = true, ports.ByRule+"plans of class "+p.RiskClass+" need no person"
		if atOnce {
			d.Reason = ports.ByItself + "this project works without a person, and the policy sends no plan of class " + p.RiskClass + " to one"
		}
		return d, nil
	}
	if g.log == "" {
		d.Reason = "this plan needs a person, and approvals need the audit log"
		return d, nil
	}
	recs, err := audit.Read(g.log)
	if err != nil {
		return d, err
	}
	want := policy.Want(t, p)
	hash := want.Hash()
	ask := func(reason string) {
		d = ports.Decision{Wait: true, Reason: reason, Policy: g.policy.ID}
		err = g.env.Record("approval.wanted", t.Key, want.Detail())
	}
	_, answer := policy.Answer(recs, hash)
	switch {
	case answer == nil:
		d.Wait, d.Reason = true, "waiting for a person to approve the plan"
		// A question that another plan has replaced is not on the page any more, so it is asked anew.
		if !slices.ContainsFunc(policy.Open(recs), func(w policy.Wanted) bool { return w.Hash() == hash }) {
			ask(d.Reason)
		}
	case !answer.Approve:
		d.Reason = "the plan was rejected by " + answer.By
	default:
		who, ok := g.policy.LoginOf(answer.By)
		d = g.policy.MayApprove(want, who.ID, who.Role)
		if !ok {
			d.Reason = "the policy file gives this person no role"
		}
		if d.Allow {
			d.Reason = "the plan was approved by " + answer.By
		} else { // the policy has changed since, and somebody else can still decide
			ask(fmt.Sprintf("the approval of %s does not count any more (%s), so the plan waits for another person", answer.By, d.Reason))
		}
	}
	return d, err
}

// diffOf returns the patch behind a request. Without it nothing can merge alone.
func diffOf(o ports.Opened) []byte { return o.Patch }

func (g *gates) Opened(_ context.Context, o ports.Opened) (ports.Decision, error) {
	d := ports.Decision{Reason: "without an audit log a person merges", Policy: g.policy.ID, Person: true}
	if g.log == "" {
		return d, nil
	}
	recs, err := audit.Read(g.log)
	if err != nil {
		return d, err
	}
	diff := diffOf(o)
	d.Person = g.person(o, diff)
	d.Reason, err = autonomy.OpenAt(func(action, job string, detail any) error {
		if x, ok := detail.(autonomy.Opened); ok && x.Second != nil {
			if err := keep(g.env.Data, diff); err != nil {
				return fmt.Errorf("the patch for the second review: %w", err)
			}
		}
		return g.env.Record(action, job, detail)
	}, g.env.Config, g.env.Route, o, diff, originOf(recs, o.Job))
	return d, err
}

// person reports whether nothing but a person can merge this request. A level at which a machine may merge, now or once
// it has earned that, is a no, and so is a second review that may decide.
func (g *gates) person(o ports.Opened, diff []byte) bool {
	c, r := g.env.Config, g.env.Route
	if r.MayMerge() == 2 && o.Level != "observe" && slices.ContainsFunc(r.SecondClasses(), r.Asks) {
		if second, _ := autonomy.SecondFor(c, r, o.Class, diff); second != nil {
			return false
		}
	}
	if o.Level != "auto" && o.Level != "auto_now" {
		return true
	}
	class := cmp.Or(autonomy.Detect(diff), o.Class)
	return class == "" || class == "unclassified" || slices.Contains(c.Protected(), class)
}

// may refuses a command that the role of its caller does not allow.
func may(e command.Env, action string) error {
	p, err := policy.Load(e.Config)
	if err != nil {
		return err
	}
	if d := p.Authorize(ports.AuthRequest{Actor: e.Actor, Role: e.Role, Action: action}); !d.Allow {
		return errors.New("refused: " + d.Reason)
	}
	return nil
}

func sweep(ctx context.Context, e command.Env, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	if err := may(e, "start"); err != nil {
		return err
	}
	did, err := Sweep(ctx, e)
	for _, l := range did {
		fmt.Println(l)
	}
	recs, readErr := audit.Read(audit.File(e.Data))
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	for k, t := range autonomy.Replay(recs, false).Trust {
		b, _ := json.Marshal(map[string]any{"route": k.Route, "class": k.Class, "right_in_a_row": t.Streak, "needed": autonomy.Needed,
			"practised_revert": t.Practised, "auto_unlocked": t.Unlocked()})
		fmt.Println(string(b))
	}
	return err
}

// Sweep looks at the open requests of every route, and merges where auto is unlocked.
func Sweep(ctx context.Context, e command.Env) ([]string, error) {
	return Follow(ctx, e, func(i int) (ports.Forge, error) {
		return router.Forge(ports.Env{Config: e.Config, Route: e.Config.Routes[i]})
	}, true)
}

// Follow is Sweep with the forges of the caller. Without merge it only records what others did.
func Follow(ctx context.Context, e command.Env, forge func(route int) (ports.Forge, error), merge bool) ([]string, error) {
	if !e.Config.Feature("gates").On || !e.Config.Feature("audit").On {
		return nil, errors.New("autonomy needs the features gates and audit")
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return nil, err
	}
	record := func(action, job string, detail any) error {
		_, err := log.Append(e.Actor, action, job, detail)
		return err
	}
	var did []string
	var errs []error
	for i, r := range e.Config.Routes {
		g, _, err := ports.One[ports.Gates](ports.Env{Config: e.Config, Route: r, Record: record, Data: filepath.Join(e.Data, e.Config.Folder(i))}, "gates")
		if err != nil { // a policy that cannot answer allows no merge
			errs = append(errs, err)
			continue
		}
		var may func(job, class string) ports.Decision
		if x, ok := g.(interface {
			MayMerge(actor, job, class string) ports.Decision
		}); ok {
			may = func(job, class string) ports.Decision { return x.MayMerge(e.Actor, job, class) }
		}
		f, err := forge(i)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s := autonomy.Sweeper{Read: log.Records, Record: record, Forge: f, Config: e.Config, Route: r, Protected: e.Config.Protected(), May: may, Watch: !merge, Quiet: Quiet}
		if r.MayMerge() == 2 || r.WantsDark() { // the last merges before the dark ended still need an answer
			env := ports.Env{Config: e.Config, Route: r, Record: record, Data: filepath.Join(e.Data, e.Config.Folder(i))}
			last := question{env: env, forge: bare(f)}
			s.Now, s.Look, s.Second = last.ask, last.look, asker{env: env, log: log, actor: e.Actor, data: e.Data}.second
			if x, ok := last.forge.(ports.Guarded); ok {
				d, err := s.Follow(ctx, x.MainCI)
				did, errs = append(did, d...), append(errs, err)
			}
		}
		d, err := s.Sweep(ctx)
		did, errs = append(did, d...), append(errs, err)
		if recs, err := log.Records(); err != nil {
			errs = append(errs, err)
		} else {
			errs = append(errs, forget(filepath.Join(e.Data, e.Config.Folder(i)), recs))
		}
	}
	return did, errors.Join(errs...)
}

func reverted(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("reverted", flag.ContinueOnError)
	practised := fs.Bool("practised", false, "it was a planned exercise")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("reverted needs one job, for example: reverted --practised T-1")
	}
	if err := may(e, "cancel"); err != nil {
		return err
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	job := fs.Arg(0)
	if !slices.ContainsFunc(recs, func(r audit.Record) bool { return r.Job == job }) {
		return audit.Missing(recs, job, "record")
	}
	// An exercise is half of what unlocks a merge without a person, so ask like undo does. A real
	// revert only locks, so a policy that stops new work does not have to stop it.
	action := "cancel"
	if *practised {
		action = "start"
	}
	env := ports.Env{Config: e.Config, Data: filepath.Join(e.Data, "reverted"), Record: func(action, job string, detail any) error {
		_, err := log.Append(e.Actor, action, job, detail)
		return err
	}}
	g, ok, err := ports.One[ports.Gates](env, "gates")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("feature gates is off")
	}
	d := g.Authorize(ports.AuthRequest{Actor: e.Actor, Role: e.Role, Action: action, Job: job})
	if err := env.Record("gate.follow_up", job, d); err != nil {
		return err
	}
	if !d.Allow {
		return errors.New("refused: " + d.Reason)
	}
	if !*practised {
		for _, u := range autonomy.Replay(recs, false).Units { // a merge of another project in the same repo counts too
			for _, r := range e.Config.Routes {
				if u.Job != job || r.MayMerge() < 2 && !r.WantsDark() || !(autonomy.Sweeper{Config: e.Config, Route: r}).Here(u) {
					continue
				}
				if err := autonomy.TurnOff(e.Config, recs, env.Record, job, "reverted "+u.Repo+"#"+u.ID, r, "the change of "+job+" was taken back"); err != nil {
					return err
				}
				break
			}
		}
	}
	return autonomy.Revert(recs, env.Record, job, *practised)
}
