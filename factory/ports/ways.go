package ports

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

var ways = map[string]Way{"builtin": {Title: "Through the API, with a key",
	About: "Proofmill holds the key and adds it outside the sandbox, and the provider of the model bills the use."}}

// Describe says what a provider of model_choice is, in the init function that registers it.
func Describe(provider string, w Way) { ways[provider] = w }

// AskWay lets an external provider describe itself. Package provider sets it.
var AskWay func(Env) (Way, error)

// WayOf describes a provider of model_choice, also one that says nothing about itself.
func WayOf(env Env, name string) Way {
	if w, ok := ways[name]; ok {
		return w
	}
	w := Way{Title: name, About: "This provider does not describe itself."}
	if strings.HasPrefix(name, "exec:") && AskWay != nil {
		env.Name, env.Settings = name, env.Config.Feature("model_choice").Settings
		told, err := AskWay(env)
		if err != nil {
			w.Needs = func(Env) []string { return []string{"The program does not answer: " + err.Error() + "."} }
			return w
		}
		if told.Title == "" {
			told.Title = w.Title
		}
		if told.About == "" {
			told.About = w.About
		}
		return told
	}
	return w
}

// Fits says in one sentence why role cannot work with this way, or nil.
func (w Way) Fits(role string) error {
	if len(w.Roles) == 0 || slices.Contains(w.Roles, role) {
		return nil
	}
	return Final(fmt.Errorf("the %s cannot reach its model with %q, which works only for: %s", role, w.Title, strings.Join(w.Roles, ", ")))
}

// Levels lists how hard a model can think that a role reaches this way with a harness.
func (w Way) Levels(harness string) []string {
	if len(w.Efforts) > 0 {
		return slices.Clone(w.Efforts)
	}
	return config.Levels(harness)
}

// Levels keeps those of all that the model has, and every one when its provider reports nothing.
func (o Offer) Levels(all []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(name string) bool { return o.Efforts != nil && !slices.Contains(o.Efforts, name) })
}

// CheckEffort says in one sentence why the model of role cannot think as hard as the settings want, or nil.
func CheckEffort(env Env, role string) error {
	c := env.Config
	level := c.Efforts[role]
	if level == "" {
		return nil
	}
	harness := c.Models[role].Harness
	if err := config.CheckEffort(harness, level, WayOf(env, c.Way(role)).Levels(harness)); err != nil {
		return Final(fmt.Errorf("the model of the %s cannot work: %w", role, err))
	}
	return nil
}

// byRole lets one choice of a way count everywhere: for the worker of a role, for the sandbox that it
// needs, and for what its dollars mean.
func byRole[T any](env Env, p T) T {
	var out any = p
	switch p := any(p).(type) {
	case Models:
		out = &chosen{env: env, main: p, made: map[string]Models{}}
	case Sandbox:
		for _, name := range env.Config.Ways() {
			if name != "builtin" {
				out = &boxes{env: env, main: p, made: map[string]Sandbox{}}
			}
		}
	}
	if t, ok := out.(T); ok {
		return t
	}
	return p
}

type chosen struct {
	env  Env
	main Models
	mu   sync.Mutex
	made map[string]Models
}

func (c *chosen) Worker(role string) (Worker, error) {
	name := c.env.Config.Way(role)
	if w, ok := ways[name]; ok {
		if err := w.Fits(role); err != nil {
			return Worker{}, err
		}
	}
	if name == c.env.Config.Way(config.EveryRole) {
		return thinking(c.env, c.main, role)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.made[name]
	if m == nil {
		var err error
		if m, err = made[Models](c.env, "model_choice", name); err != nil {
			return Worker{}, err
		}
		c.made[name] = m
	}
	return thinking(c.env, m, role)
}

// thinking makes the worker of role with the effort of the settings, and none with a level that the way does
// not have.
func thinking(env Env, m Models, role string) (Worker, error) {
	level := env.Config.Efforts[role]
	if err := CheckEffort(env, role); err != nil {
		return Worker{}, err
	}
	if t, ok := m.(Thinker); ok && level != "" {
		return t.WorkerAt(role, level)
	}
	return m.Worker(role)
}

type boxes struct {
	env  Env
	main Sandbox
	mu   sync.Mutex
	made map[string]Sandbox
}

// of returns the sandbox for the workers of role, and what is known about its way.
func (b *boxes) of(role string) (Sandbox, Way, error) {
	if role == "" { // a check: no model
		return b.main, Way{}, nil
	}
	w := WayOf(b.env, b.env.Config.Way(role))
	if w.Sandbox == "" || slices.Contains(b.env.Config.Feature("sandbox").Names(), w.Sandbox) {
		return b.main, w, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.made[w.Sandbox]
	if s == nil {
		var err error
		if s, err = made[Sandbox](b.env, "sandbox", w.Sandbox); err != nil {
			return nil, w, err
		}
		b.made[w.Sandbox] = s
	}
	return s, w, nil
}

func (b *boxes) Run(ctx context.Context, r Run) (Outcome, error) {
	s, w, err := b.of(cmp.Or(r.ModelRole, r.Role))
	if err != nil {
		return Outcome{}, fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	if w.Estimated {
		ctx = audit.Estimate(ctx)
	}
	ctx = audit.WithEffort(ctx, b.env.Config.Efforts[cmp.Or(r.ModelRole, r.Role)])
	o, err := s.Run(ctx, r)
	o.Usage.Estimated = o.Usage.Estimated || w.Estimated && o.Usage.USD > 0
	return o, err
}

func (b *boxes) Ready(ctx context.Context, image string) error { return b.main.Ready(ctx, image) }

// ReadyFor asks the sandbox that the workers of role run in.
func ReadyFor(ctx context.Context, s Sandbox, role, image string) error {
	if b, ok := s.(*boxes); ok {
		of, _, err := b.of(role)
		if err != nil {
			return err
		}
		s = of
	}
	return s.Ready(ctx, image)
}

// Clean also cleans the sandboxes that only one role uses.
func (b *boxes) Clean() (err error) {
	for role := range b.env.Config.Ways() {
		_, _, err2 := b.of(role)
		err = errors.Join(err, err2)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range append(slices.Collect(maps.Values(b.made)), b.main) {
		if c, ok := s.(Cleaner); ok {
			err = errors.Join(err, c.Clean())
		}
	}
	return err
}

// Reached is one way that is in use, for doctor and the setup page.
type Reached struct {
	Role    string // or config.EveryRole
	Name    string
	Way     Way
	Unfit   []string // roles that cannot use it, one sentence each
	Missing []string // what has to happen before a job can work
}

// Reach describes every way in use, the one for all roles first, and says what it still needs.
func Reach(env Env) (out []Reached) {
	c := env.Config
	all := c.Ways()
	needs := map[string]bool{}
	for _, role := range slices.Sorted(maps.Keys(all)) { // EveryRole sorts before each name
		x := Reached{Role: role, Name: all[role], Way: WayOf(env, all[role])}
		roles := []string{role}
		if role == config.EveryRole {
			roles = []string{"writer"}
			for port, usual := range map[string]string{"plan": "planner", "review_agent": "reviewer"} {
				if name, _ := c.Feature(port).Settings["model"].(string); name != "" {
					usual = name
				}
				if c.Feature(port).On && all[usual] == "" {
					roles = append(roles, usual)
				}
			}
			if all["writer"] != "" {
				roles = roles[1:]
			}
			slices.Sort(roles)
		}
		for _, r := range roles {
			if err := x.Way.Fits(r); err != nil {
				x.Unfit = append(x.Unfit, sentence(err.Error()))
			}
		}
		for _, r := range slices.Sorted(maps.Keys(c.Efforts)) {
			if _, own := all[r]; r != role && (own || role != config.EveryRole) {
				continue // it is on another way
			}
			if err := CheckEffort(env, r); err != nil {
				x.Unfit = append(x.Unfit, sentence(err.Error()))
			}
		}
		if x.Way.Needs != nil && !needs[x.Name] {
			needs[x.Name] = true
			env.Name, env.Settings = x.Name, c.Feature("model_choice").Settings
			x.Missing = append(x.Missing, x.Way.Needs(env)...)
		}
		out = append(out, x)
	}
	return out
}

func sentence(s string) string { return strings.ToUpper(s[:1]) + s[1:] + "." }
