package gates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/audit"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
)

// kept is the file with the judged patch of a request. The name is its sum, so a file with another content shows.
func kept(route, sum string) string { return filepath.Join(route, "second", sum+".patch") }

// keep stores the patch before the record that names it, because only the exact bytes can be asked about later.
func keep(route string, diff []byte) error {
	file := kept(route, autonomy.PatchSum(diff))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".new-") // nobody else can read it
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(diff)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

// forget removes the patches of requests that are merged or closed. A new one can be there before its record.
func forget(route string, recs []audit.Record) error {
	files, err := os.ReadDir(filepath.Join(route, "second"))
	if errors.Is(err, fs.ErrNotExist) || len(files) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	wanted := autonomy.Wanted(recs)
	var errs []error
	for _, f := range files {
		sum, ours := strings.CutSuffix(f.Name(), ".patch")
		if info, err := f.Info(); !ours || wanted[sum] || err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		if err := os.Remove(filepath.Join(route, "second", f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// asker asks a model for the second review of a request.
type asker struct {
	env   ports.Env // of the route
	log   *audit.Log
	actor string
	data  string // of the whole factory
}

func (a asker) second(ctx context.Context, u *autonomy.Unit) (r autonomy.Review, err error) {
	c := a.env.Config
	recs, err := a.log.Records()
	if err != nil {
		return r, err
	}
	in := autonomy.SecondIn{Places: u.Second.Places, Role: c.SecondReviewer(), Limits: c.WorkerLimits()}
	if in.Ticket, in.Plan, err = autonomy.LastPlan(recs, u.Job); err != nil {
		return r, err
	}
	if in.Patch, err = a.patch(u.Second); err != nil {
		return r, err
	}
	models, ok, err := ports.One[ports.Models](a.env, "model_choice")
	if err != nil || !ok {
		return r, errors.Join(errors.New("model choice is off"), err)
	}
	if in.Worker, err = models.Worker(in.Role); err != nil {
		return r, fmt.Errorf("no model for the role %s: %w", in.Role, err)
	}
	if err := a.stranger(recs, models, u.Job, in.Role, in.Worker.Model); err != nil {
		return r, err
	}
	box, ok, err := ports.One[ports.Sandbox](a.env, "sandbox")
	if err != nil || !ok {
		return r, errors.Join(errors.New("the sandbox is off"), err)
	}
	in.Sandbox = box

	ctx, end := a.patient(ctx, in.Limits.TimeoutS)
	defer end()
	ctx, done := audit.WatchProject(ctx, a.log, a.actor, results.SecondReview+u.Job, results.Name(a.env.Route), c.Limit("usd_per_run"), c.Limit("usd_per_day"), c.Limit("usd_per_project_day"))
	defer done()
	if limit := audit.Limit(ctx); limit != nil {
		return r, limit
	}
	if err := box.Ready(ctx, in.Worker.Image); err != nil {
		return r, err
	}
	r, used, err := autonomy.AskSecond(ctx, in)
	stopped := audit.Limit(ctx) // it says more than "context canceled"
	if limit := audit.Settle(ctx, used); stopped == nil {
		stopped = limit
	}
	if stopped != nil {
		return r, stopped
	}
	return r, err
}

// patch reads the patch that the gates kept, and proves that it is the judged one with the same places.
func (a asker) patch(s *autonomy.Second) ([]byte, error) {
	b, err := os.ReadFile(kept(a.env.Data, s.Patch))
	if err != nil {
		return nil, fmt.Errorf("the judged patch is gone: %w", err)
	}
	if autonomy.PatchSum(b) != s.Patch {
		return nil, errors.New("the kept patch is not the one that was judged")
	}
	was, err := json.Marshal(s.Places)
	if err != nil {
		return nil, err
	}
	if now, err := json.Marshal(autonomy.Places(b)); err != nil || string(now) != string(was) {
		return nil, errors.Join(errors.New("this version finds other places in the change than the log names"), err)
	}
	return b, nil
}

// stranger refuses a model that wrote the change, or that may write one. Each model of the chain can answer.
func (a asker) stranger(recs []audit.Record, models ports.Models, job, role, model string) error {
	if model == "" {
		return errors.New("nobody can tell which model gives the second review, so it can be the one of the writer")
	}
	c := a.env.Config
	wrote := c.Writers()
	for _, r := range writing(c) { // a program of your own can choose the models, and then the settings name none
		if w, err := models.Worker(r); err == nil && w.Model != "" {
			wrote = append(wrote, w.Model)
		}
	}
	for _, r := range recs {
		var s audit.Spend
		if r.Job == job && r.Action == "usage" && json.Unmarshal(r.Detail, &s) == nil && s.Model != "" && slices.Contains(writing(c), s.Role) {
			wrote = append(wrote, s.Model)
		}
	}
	bare := func(m string) string { // PROVIDER/MODEL, and the name of a model can hold a slash too
		if _, name, ok := strings.Cut(m, "/"); ok {
			return name
		}
		return m
	}
	for _, m := range append([]string{bare(model)}, c.Chain(role)...) {
		if slices.ContainsFunc(wrote, func(w string) bool { return w == m || bare(w) == m }) {
			return fmt.Errorf("the second review would use the model of the writer: %s", m)
		}
	}
	return nil
}

// writing returns the roles under which a writer books what it uses.
func writing(c *config.Config) []string {
	return append([]string{"writer"}, slices.Collect(maps.Values(c.Labels()))...)
}

// patient gives the review its own time. A look at the requests ends after a few minutes, and a model that reads a
// long change needs more. The end of the program and an order to stop at once still end it.
func (a asker) patient(ctx context.Context, seconds int) (context.Context, func()) {
	out, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	// The deadline hides an interrupt that comes after it, so listen for that here too.
	out, quiet := signal.NotifyContext(out, os.Interrupt, syscall.SIGTERM)
	free := func() {}
	if seconds > 0 { // two answers at most, and the start of two containers
		out, free = context.WithTimeout(out, 2*time.Duration(seconds)*time.Second+2*time.Minute)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		outer := ctx.Done()
		for {
			select {
			case <-out.Done():
				return
			case <-outer:
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					cancel(ctx.Err())
				}
				outer = nil
			case <-tick.C:
				if o := control.Stopped(a.data); o != nil && o.Now {
					cancel(o)
				}
			}
		}
	}()
	return out, func() { cancel(nil); free(); quiet(); <-ended }
}

// secondAgain lets a second review decide about a class again, after a merge of that class went wrong.
func secondAgain(_ context.Context, e command.Env, args []string) error {
	if len(args) != 2 {
		return errors.New(`second-again needs a project and a class, for example: second-again "Web shop" data_deletion`)
	}
	if err := may(e, "configure"); err != nil {
		return err
	}
	i, err := autonomy.Project(e.Config, args[0])
	if err != nil {
		return err
	}
	r, class := e.Config.Routes[i], args[1]
	if why := config.PersonOnly(class); why != "" {
		return fmt.Errorf("only a person decides about %s, because %s", class, why)
	}
	if r.Decides(class) != config.SecondReview {
		return fmt.Errorf("the settings of %s do not let a second review decide about %q: set who_decides first", args[0], class)
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	if autonomy.Replay(recs, false).WentBack(e.Config, r, class) == nil {
		return fmt.Errorf("no merge has given %s back to a person in %s", class, args[0])
	}
	if err := autonomy.ChooseAgain(func(action, job string, detail any) error {
		_, err := log.Append(e.Actor, action, job, detail)
		return err
	}, e.Config, r, class); err != nil {
		return err
	}
	fmt.Printf("A second review decides about %s in %s again.\n", class, args[0])
	return nil
}
