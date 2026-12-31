package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// running holds the settings of a run that is under way. Models, the ways to reach them, limits and the
// switches of a project follow the settings file. Everything else stays as it was at the start, or at the start of the round
// when the factory keeps running.
type running struct {
	load func() (*config.Config, error)
	log  *audit.Log
	who  string
	// every is how often a round of run --watch looks for new tickets while its jobs work.
	every time.Duration

	mu   sync.Mutex
	c    *config.Config
	said string // why the newest settings are not in use

	told map[string]string // what the last round printed about each ticket
}

// round takes the whole settings file for a new round: projects and connections too.
func (l *running) round() *config.Config {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := l.load()
	if err != nil {
		l.keep(broken, err)
		return l.c
	}
	if err = usable(c, l.c); err == nil && !maps.Equal(shownText(c), shownText(l.c)) {
		_, err = l.log.Append(l.who, "config.used", "", shown(c))
	}
	if err != nil {
		l.keep(err.Error(), err)
		return l.c
	}
	l.c, l.said = c, ""
	return c
}

const broken = "the settings file has a mistake" // the error may quote what somebody typed at the wrong place, even a key

// keep says once why the last good settings stay.
func (l *running) keep(reason string, err error) {
	if err.Error() == l.said {
		return
	}
	l.said = err.Error()
	fmt.Fprintln(os.Stderr, "the changed settings cannot be used, so the run goes on with the last good ones:", err)
	if _, err := l.log.Append(l.who, "config.kept", "", map[string]string{"reason": reason}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

// newest returns the last settings that work. It is the same pointer as long as nothing changed.
func (l *running) newest() *config.Config {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := l.load()
	reason := broken
	if err == nil {
		with := l.c.Follow(c)
		if with == l.c && c.SameModels(l.c) && maps.Equal(c.Limits, l.c.Limits) && maps.Equal(c.Ways(), l.c.Ways()) {
			l.said = ""
			return l.c
		}
		next := *with
		next.Models, next.Further, next.Efforts, next.Limits, next.Features = c.Models, c.Further, c.Efforts, c.Limits, l.c.WithWays(c)
		if err = usable(&next, l.c); err == nil {
			// A change that is not in the log must not count.
			if _, err = l.log.Append(l.who, "config.used", "", shown(&next)); err == nil {
				fmt.Fprintln(os.Stderr, "the settings changed, and the next job uses the new ones")
				l.c, l.said = &next, ""
			}
		}
		if err != nil {
			reason = err.Error()
		}
	}
	if err != nil {
		l.keep(reason, err)
	}
	return l.c
}

// shownText is shown for a comparison.
func shownText(c *config.Config) map[string]string {
	out := map[string]string{}
	for k, v := range shown(c) {
		b, _ := json.Marshal(v)
		out[k] = string(b)
	}
	return out
}

// shown is what the log says about the settings. The key of a model is not in it.
func shown(c *config.Config) map[string]any {
	limits, models := config.Limits{}, map[string]string{}
	for _, r := range config.Ranges {
		limits[r.Name] = c.Limit(r.Name)
	}
	for _, name := range []string{"scale_parallel", "usd_per_job"} { // they change the number of jobs too
		if v, set := c.Limits[name]; set {
			limits[name] = v
		}
	}
	for role, m := range c.Models {
		models[role] = strings.Join(append([]string{m.Harness + " " + m.Provider + "/" + m.Model}, c.Further[role]...), ", then ")
		if level := c.Efforts[role]; level != "" {
			models[role] += ", effort " + level
		}
	}
	automation := map[string]config.Automation{}
	for i, r := range c.Routes {
		automation[cmp.Or(r.Name, c.Folder(i))] = r.Automation()
	}
	return map[string]any{"limits": limits, "models": models, "ways": c.Ways(), "automation": automation, "extra_protected_classes": c.ExtraProtected}
}

// usable says why no job could work with the models of c and the ways to reach them, when they differ
// from those of old.
func usable(c, old *config.Config) error {
	if p := c.Problems(); len(p) > 0 {
		return errors.New(strings.TrimSuffix(p[0], "."))
	}
	if c.SameModels(old) && maps.Equal(c.Ways(), old.Ways()) || len(c.Routes) == 0 {
		return nil
	}
	m, ok, err := ports.One[ports.Models](ports.Env{Config: c, Route: c.Routes[0]}, "model_choice")
	if err != nil || !ok {
		return errors.Join(errors.New("there is no model choice"), err)
	}
	if _, err := m.Worker("writer"); err != nil {
		return err
	}
	for role := range c.Models {
		if _, err := m.Worker(role); err != nil { // such as a variable that this process does not have
			return err
		}
	}
	if p := reviewer(c); len(p) > 0 {
		return errors.New(strings.TrimSuffix(p[0], "."))
	}
	return nil
}

// look is how often a run reads the settings while no job begins.
var look = 5 * time.Second

// follow gives the orchestrator of one route the new limits. It reads its file again before it
// starts a job, so more places are filled while other jobs still work. extra is how many jobs it may start
// above the limit, because others only wait.
func follow(ctx context.Context, l *running, c *config.Config, flow string, extra func() int) {
	for had := 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(look):
		}
		n, more := l.newest(), extra()
		if n == c && more == had {
			continue
		}
		if err := limit(flow, n, more); err != nil {
			fmt.Fprintln(os.Stderr, "the new limits do not reach the orchestrator, and the next look tries again:", err)
			continue
		}
		c, had = n, more
	}
}

// places is how many jobs the orchestrator starts at a time. It knows no word for no limit.
func places(c *config.Config) int {
	parallel := int(min(c.Limit("parallel"), 1_000_000))
	if !c.ScaleParallel() {
		return parallel
	}
	return Places(parallel, c.Limit("usd_per_day"), c.Limit("usd_per_job"))
}

// Places lowers parallel to the jobs that perDay pays for at perJob each. It never goes below 1, so
// that work goes on: the daily budget itself stops what it cannot pay for. Without a price for a job
// it is parallel.
func Places(parallel int, perDay, perJob float64) int {
	return int(max(1, min(float64(parallel), affordable(perDay, perJob))))
}

// affordable is how many whole jobs perDay pays for. It is infinity when nothing limits them.
func affordable(perDay, perJob float64) float64 {
	if !(perJob > 0) || math.IsInf(perDay, 1) {
		return math.Inf(1)
	}
	return math.Floor(perDay/perJob + 1e-9) // 0.3 pays for three jobs at 0.1, whatever binary fractions say
}

// parallelLine says how many jobs run at the same time, and what the daily budget has to do with it.
func parallelLine(c *config.Config) string {
	most := "none"
	if v := c.Limit("parallel"); !math.IsInf(v, 1) {
		most = strconv.Itoa(int(v))
	}
	if !c.ScaleParallel() {
		return "parallel: " + most
	}
	jobs := affordable(c.Limit("usd_per_day"), c.Limit("usd_per_job"))
	switch {
	case c.Limit("usd_per_job") == 0:
		return "parallel: " + most + " (scale_parallel needs usd_per_job)"
	case math.IsInf(jobs, 1):
		return "parallel: " + most + " (usd_per_day is none)"
	}
	return fmt.Sprintf("parallel: %d of %s (budget allows %.0f)", places(c), most, jobs)
}

// ceiling is an amount for the orchestrator, to which 0 means no limit.
func ceiling(c *config.Config, name string) float64 {
	if v := c.Limit(name); !math.IsInf(v, 1) {
		return v
	}
	return 0
}

// limit writes the limits of c into the orchestrator's own config. The router enforces the money, for
// each job with the limits that it began with. The orchestrator only stands behind that, so its
// amounts never go down while jobs from before may still run.
func limit(flow string, c *config.Config, extra int) error {
	b, err := os.ReadFile(flow)
	if err != nil {
		return err
	}
	parts := bytes.SplitN(b, []byte("---\n"), 3)
	if len(parts) != 3 {
		return errors.New("the orchestrator's config has another form")
	}
	var front map[string]any
	if err := json.Unmarshal(parts[1], &front); err != nil {
		return err
	}
	agent, ok := front["agent"].(map[string]any)
	if !ok {
		return errors.New("the orchestrator's config has no agent")
	}
	agent["max_concurrent_agents"] = places(c) + extra
	for key, name := range map[string]string{"max_cost_usd": "usd_per_run", "max_daily_cost_usd": "usd_per_day"} {
		was, _ := agent[key].(float64)
		if now := ceiling(c, name); was == 0 || now == 0 {
			agent[key] = 0
		} else {
			agent[key] = max(was, now)
		}
	}
	if b, err = json.MarshalIndent(front, "", "  "); err != nil {
		return err
	}
	part := filepath.Join(filepath.Dir(flow), ".WORKFLOW.part")
	if err := os.WriteFile(part, []byte("---\n"+string(b)+"\n---\n"+string(parts[2])), 0o600); err != nil {
		return err
	}
	return os.Rename(part, flow)
}
