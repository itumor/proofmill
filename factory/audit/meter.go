package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// ErrLimit is the cause of a context that Watch cancelled.
var ErrLimit = errors.New("stopped")

// ErrNoPrice stands next to ErrLimit when a run stopped because a model call had no price.
var ErrNoPrice = errors.New("a model call has no price")

// Spend is the detail of a "usage" record. The cost of a job is the sum of its usage records.
type Spend struct {
	Role  string         `json:"role"`
	Model string         `json:"model"`
	Usage contract.Usage `json:"usage"`
}

// ProjectSpend is how a "usage" record is written: a Spend with the name of the project whose job it was.
// Work that belongs to no project has no name, and neither have the records of older versions.
type ProjectSpend struct {
	Spend
	Project string `json:"project,omitempty"`
}

// EffortSpend is a "usage" record with how hard the model was told to think. Without a level the record is the
// same as a ProjectSpend.
type EffortSpend struct {
	ProjectSpend
	Effort string `json:"effort,omitempty"`
}

// spent is the money of each day (UTC), kept up to date with the log. It holds all days, because the clock of
// a machine can jump back over midnight, and then an earlier day goes on.
type spent map[string]daily

type daily struct {
	usd      float64
	guess    bool // some of it is an estimate
	projects map[string]amount
}

// amount is what one project used.
type amount struct {
	usd   float64
	guess bool
}

func (s *spent) add(r Record) {
	var d ProjectSpend
	if r.Action != "usage" || json.Unmarshal(r.Detail, &d) != nil || len(r.At) < 10 {
		return
	}
	if *s == nil {
		*s = spent{}
	}
	day := (*s)[r.At[:10]]
	day.usd += d.Usage.USD
	day.guess = day.guess || d.Usage.Estimated
	if d.Project != "" {
		if day.projects == nil {
			day.projects = map[string]amount{}
		}
		p := day.projects[d.Project]
		day.projects[d.Project] = amount{p.usd + d.Usage.USD, p.guess || d.Usage.Estimated}
	}
	(*s)[r.At[:10]] = day
}

// Today returns the US dollars that all jobs used today (UTC), and whether some of it is an estimate.
func (l *Log) Today() (usd float64, guess bool, err error) { return l.refresh() }

// today is what all jobs used today (UTC). The caller holds the lock.
func (l *Log) today() daily { return l.spent[time.Now().UTC().Format(time.DateOnly)] }

// projectToday is what the jobs of one project used today (UTC). The caller holds the lock.
func (l *Log) projectToday(name string) amount { return l.today().projects[name] }

type (
	meterKey    struct{}
	estimateKey struct{}
	effortKey   struct{}
)

// Estimate marks every use that is booked with this context as an estimate that nobody bills.
func Estimate(ctx context.Context) context.Context {
	return context.WithValue(ctx, estimateKey{}, true)
}

func estimated(ctx context.Context) bool { return ctx.Value(estimateKey{}) != nil }

// WithEffort names how hard the model thinks in every use that Report books with this context. Empty: the
// default of the model.
func WithEffort(ctx context.Context, level string) context.Context {
	return context.WithValue(ctx, effortKey{}, level)
}

func effort(ctx context.Context) string {
	level, _ := ctx.Value(effortKey{}).(string)
	return level
}

type meter struct {
	log        *Log
	actor, job string
	run, day   float64
	project    string  // empty: the run belongs to no project
	projectDay float64 // for all runs of the project
	cancel     context.CancelCauseFunc
	mu         sync.Mutex
	usd        float64        // of the whole run
	guess      bool           // some of it is an estimate
	stage      contract.Usage // reported since the last Settle
	stop       error
}

// Watch starts the meter of one run. The returned context ends with ErrLimit as its cause as soon
// as the run costs more than run, or all runs of this day (UTC) more than day, in US dollars.
// Infinity is no limit.
// Call done when the run is over.
func Watch(ctx context.Context, log *Log, actor, job string, run, day float64) (watched context.Context, done func()) {
	return WatchProject(ctx, log, actor, job, "", run, day, math.Inf(1))
}

// WatchProject is Watch for a run that belongs to a project. The run also ends as soon as all runs of
// this project cost more than projectDay on this day (UTC), and it does not start when they used that
// up already. The usage is booked with the name of the project.
func WatchProject(ctx context.Context, log *Log, actor, job, project string, run, day, projectDay float64) (watched context.Context, done func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	m := &meter{log: log, actor: actor, job: job, run: run, day: day, project: project, projectDay: projectDay, cancel: cancel}
	today, guess, err := log.refresh()
	if err != nil {
		m.halt(fmt.Errorf("%w: the use of this day cannot be read: %w", ErrLimit, err))
	}
	if today > 0 && today >= day {
		m.halt(fmt.Errorf("%w: today's runs used %.2f of %.2f US dollars (usd_per_day)%s", ErrLimit, today, day, note(guess)))
	}
	log.mu.Lock()
	mine := log.projectToday(project)
	log.mu.Unlock()
	if mine.usd > 0 && mine.usd >= projectDay {
		m.halt(m.overProject(mine))
	}
	return context.WithValue(ctx, meterKey{}, m), func() { cancel(nil) }
}

// Report books the use of one model call. The model proxy calls it after each answer, with the
// context that Sandbox.Run got. An error means: answer no further call of this run.
func Report(ctx context.Context, role, model string, u contract.Usage) error {
	m, ok := ctx.Value(meterKey{}).(*meter)
	if !ok {
		return errors.New("this context has no meter, see audit.Watch")
	}
	u.Estimated = u.Estimated || estimated(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stage = contract.Usage{InputTokens: m.stage.InputTokens + u.InputTokens, OutputTokens: m.stage.OutputTokens + u.OutputTokens, USD: m.stage.USD + u.USD}
	return m.book(role, model, effort(ctx), u, u.Measured || u.USD > 0) // the proxy reports the highest possible price when the real one is unknown
}

// Settle books what a finished stage of the run used, minus what Report booked since the last
// Settle. It covers providers that only know their usage at the end. Call it after every stage,
// also after one that failed or used nothing.
func Settle(ctx context.Context, stage contract.Usage) error {
	m, ok := ctx.Value(meterKey{}).(*meter)
	if !ok {
		return errors.New("this context has no meter, see audit.Watch")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	live := m.stage
	m.stage = contract.Usage{}
	rest := contract.Usage{InputTokens: max(0, stage.InputTokens-live.InputTokens), OutputTokens: max(0, stage.OutputTokens-live.OutputTokens),
		USD: stage.USD, Measured: stage.Measured, Estimated: stage.Estimated || estimated(ctx)}
	if stage.USD >= 0 {
		rest.USD = max(0, stage.USD-live.USD)
	}
	if rest.InputTokens == 0 && rest.OutputTokens == 0 && rest.USD >= 0 && rest.USD < 1e-9 {
		return m.stop
	}
	return m.book("rest", "", "", rest, rest.Measured)
}

func (m *meter) book(role, model, level string, u contract.Usage, known bool) error {
	// NaN compares false with everything, so it would pass each limit below.
	if !(u.USD >= 0) || math.IsInf(u.USD, 0) || u.InputTokens < 0 || u.OutputTokens < 0 {
		return m.halt(fmt.Errorf("%w: a model call reported an impossible usage", ErrLimit))
	}
	m.usd += u.USD
	m.guess = m.guess || u.Estimated
	m.log.mu.Lock()
	_, err := m.log.append(m.actor, "usage", m.job, EffortSpend{ProjectSpend{Spend{role, model, u}, m.project}, level})
	today := m.log.today()
	mine := today.projects[m.project]
	m.log.mu.Unlock()
	switch {
	case err != nil:
		return m.halt(fmt.Errorf("%w: usage cannot be recorded: %w", ErrLimit, err))
	case !known && !(math.IsInf(m.run, 1) && math.IsInf(m.day, 1) && math.IsInf(m.projectDay, 1)):
		return m.halt(fmt.Errorf("%w: %w, so the limits cannot be checked", ErrLimit, ErrNoPrice))
	case m.usd > m.run:
		return m.halt(fmt.Errorf("%w: this run used %.2f of %.2f US dollars (usd_per_run)%s", ErrLimit, m.usd, m.run, note(m.guess)))
	case today.usd > m.day:
		return m.halt(fmt.Errorf("%w: today's runs used %.2f of %.2f US dollars (usd_per_day)%s", ErrLimit, today.usd, m.day, note(today.guess)))
	case mine.usd > m.projectDay:
		return m.halt(m.overProject(mine))
	}
	return m.stop
}

// overProject does not name the project: its name is free text, and people and programs read the cause
// of a stop from this sentence.
func (m *meter) overProject(used amount) error {
	return fmt.Errorf("%w: this project used %.2f of %.2f US dollars today%s (usd_per_project_day)", ErrLimit, used.usd, m.projectDay, note(used.guess))
}

// note keeps a limit from sounding like a bill.
func note(guess bool) string {
	if guess {
		return ", which holds an estimate that is not billed"
	}
	return ""
}

// halt ends the run. The first reason stays.
func (m *meter) halt(why error) error {
	if m.stop == nil {
		m.stop = why
		m.cancel(why)
		m.log.Append(m.actor, "limit", m.job, map[string]string{"reason": why.Error()}) // the run ends with or without it
	}
	return m.stop
}

// Limit returns why Watch stopped ctx, or nil.
func Limit(ctx context.Context) error {
	if err := context.Cause(ctx); errors.Is(err, ErrLimit) {
		return err
	}
	return nil
}
