// Package config loads factory.yaml, validates it and finds the mistakes a schema cannot express.
package config

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/contract"
)

type Connection struct {
	Type   string `json:"type"`
	Flavor string `json:"flavor"`
	URL    string `json:"url"`
	Token  string `json:"token"` // a reference, never the secret itself
	CAFile string `json:"ca_file"`
	// Approver is the credential of a second account, which approves what the factory merges at once.
	Approver string `json:"approver"`
	Path     string `json:"path"` // a folder for type file, otherwise the project with the tickets
	// Statuses names what todo, review and done are called in this tracker.
	Statuses map[string]string `json:"statuses"`
}

type Route struct {
	Name string `json:"name,omitempty"` // for people only, nothing depends on it
	From struct {
		Connection string   `json:"connection"`
		Path       string   `json:"path,omitempty"` // instead of the path of the connection
		Query      string   `json:"query"`
		Labels     []string `json:"labels"`
	} `json:"from"`
	To struct {
		Connection string   `json:"connection"`
		Repos      []string `json:"repos"`
		Order      []string `json:"order"`
	} `json:"to"`
	Pack     []string `json:"pack"`
	Engine   string   `json:"engine"`
	Autonomy any      `json:"autonomy"` // a level, or a map of change class to level
	// Whether the ticket is closed after the merge; see Closes. It is left out when it is not set, so that
	// finished work of an older version keeps its print.
	CloseTicket *bool `json:"close_ticket,omitempty"`
	// How often a job tries again after a failure. Without it, limits.repair_rounds counts. It is left
	// out when it is not set, so that finished work of an older version keeps its print.
	Recover *int `json:"recover,omitempty"`
	// Bots are the accounts whose open requests with a failed CI become jobs. The names must match exactly.
	Bots []string `json:"bots,omitempty"`
	// ResolveConflicts lets the factory solve the merge conflicts of its own open requests.
	ResolveConflicts bool `json:"resolve_conflicts,omitempty"`
	// WaitWithConflicts leaves a later conflict of a finished request to the person who has to merge it.
	WaitWithConflicts bool `json:"wait_with_conflicts,omitempty"`
	// KeepBoth are files in which the lines that both sides of a conflict added are kept without the writer.
	KeepBoth []string `json:"keep_both,omitempty"`
	// HoldOverlap lets a job wait while an open request of another ticket changes a file of its plan.
	HoldOverlap bool `json:"hold_overlap,omitempty"`
	// Orchestrate lets a job start only when the order of the open tickets says that it may.
	Orchestrate bool `json:"orchestrate,omitempty"`
	// ReplaceEmptyChecks lets the planner replace, once and before the writer starts, the acceptance checks of its plan
	// that prove nothing.
	ReplaceEmptyChecks bool `json:"replace_empty_checks,omitempty"`
	// ReserveTickets lets a job start only when no other factory has its ticket; see the package reserve.
	ReserveTickets bool `json:"reserve_tickets,omitempty"`
	// Parallel is the most places of limits.parallel that this project uses while projects work side by side; see
	// Config.SideBySide. 0: only limits.parallel counts.
	Parallel int `json:"parallel,omitempty"`
	// RepeatStop ends a job when its writer makes a patch again that was refused before.
	RepeatStop bool `json:"repeat_stop,omitempty"`
	// BaselineTest is false for a project that gets no setup request with a first test; see Baseline.
	BaselineTest *bool `json:"baseline_test,omitempty"`
	// RepairMain lets the factory repair the target branch when the checks fail after a merge of its own.
	RepairMain bool `json:"repair_main,omitempty"`
	// AutoMode turns on everything that the factory can do without a person; see Conflicts and Level.
	AutoMode bool `json:"auto_mode,omitempty"`
	// Mode is "dark" for a project that asks to run without people. The word alone turns only the
	// protections on: as long as Dark is false, a person merges, whatever the other switches say.
	Mode string `json:"mode,omitempty"`
	// Dark says that an admin turned the mode on and every condition for it is met now. It is never read
	// from a file. Whoever loads the settings without asking the log leaves it false.
	Dark bool `json:"-"`
	// WhoDecides names for a class of change that always waits for a person who decides in place of that
	// person: SecondReview. A class without an entry stays with a person; see Decides.
	WhoDecides map[string]string `json:"who_decides,omitempty"`
}

// WantsDark says whether the settings ask for a project without people. Dark says whether it is one.
func (r Route) WantsDark() bool { return r.Mode == "dark" }

// Alone says whether the factory does everything that it can do without a person. A project that asks for
// the dark and may not have it does not fall back to auto mode, but to a person.
func (r Route) Alone() bool {
	if r.WantsDark() {
		return r.Dark
	}
	return r.AutoMode
}

// Holds says whether a job waits while an open request of another ticket changes a file of its plan.
func (r Route) Holds() bool { return r.WantsDark() || r.HoldOverlap }

// StopsRepeats says whether a job ends when its writer makes a refused patch again.
func (r Route) StopsRepeats() bool { return r.WantsDark() || r.RepeatStop }

// Baseline says whether a new project whose packs find no test gets a setup request with one, before its other jobs.
func (r Route) Baseline() bool { return r.BaselineTest == nil || *r.BaselineTest }

// Conflicts says whether the factory solves the merge conflicts of its own open requests.
func (r Route) Conflicts() bool { return r.Alone() || r.ResolveConflicts }

// WaitsWithConflicts says whether a later conflict of a request that a person has to merge waits for that person.
func (r Route) WaitsWithConflicts() bool { return r.WaitWithConflicts && r.Conflicts() }

// RepairsMain says whether the factory repairs the target branch after a merge of its own broke it.
func (r Route) RepairsMain() bool { return r.Alone() || r.RepairMain }

// Closes says whether the ticket of a job is closed when all its requests are merged.
func (r Route) Closes() bool { return r.Alone() || r.CloseTicket == nil || *r.CloseTicket }

// Level returns the autonomy for one change class. auto_now merges without earning it first. Protected classes never rise above propose.
func (r Route) Level(class string, protected []string) string {
	level := "propose"
	switch a := r.Autonomy.(type) {
	case string:
		level = a
	case map[string]any:
		level, _ = a["default"].(string)
		if s, ok := a[class].(string); ok {
			level = s
		}
	}
	if r.Alone() {
		level = "auto_now"
	} else if r.WantsDark() && (level == "auto" || level == "auto_now") {
		level = "propose"
	}
	if level != "observe" && slices.Contains(protected, class) {
		return "propose"
	}
	return level
}

type Feature struct {
	On       bool
	Settings map[string]any // the whole block, for the provider
}

func (f *Feature) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &f.Settings); err != nil {
		return err
	}
	f.On, _ = f.Settings["on"].(bool)
	return nil
}

// Names returns the configured providers, or "builtin".
func (f Feature) Names() []string {
	switch p := f.Settings["provider"].(type) {
	case string:
		return []string{p}
	case []any:
		var out []string
		for _, n := range p {
			if n, ok := n.(string); ok {
				out = append(out, n)
			}
		}
		return out
	}
	return []string{"builtin"}
}

// Labels is the table model_choice.labels: a label of a ticket, and the entry in models that writes then.
func (c *Config) Labels() map[string]string {
	table, _ := c.Feature("model_choice").Settings["labels"].(map[string]any)
	out := map[string]string{}
	for label, profile := range table {
		out[label], _ = profile.(string)
	}
	return out
}

// Writer returns the entry in models that writes for a ticket with these labels: the one that the table
// selects, or "writer". Upper and lower case are the same, as in most trackers. Labels that select
// different ones are an error, because only a person knows which one is right.
func (c *Config) Writer(labels []string) (string, error) {
	table := c.Labels()
	var profiles, said []string
	for _, label := range slices.Sorted(maps.Keys(table)) {
		if !slices.ContainsFunc(labels, func(have string) bool { return strings.EqualFold(have, label) }) {
			continue
		}
		said = append(said, fmt.Sprintf("%q selects %s", label, table[label]))
		if !slices.Contains(profiles, table[label]) {
			profiles = append(profiles, table[label])
		}
	}
	switch len(profiles) {
	case 0:
		return "writer", nil
	case 1:
		return profiles[0], nil
	}
	return "", fmt.Errorf("refused: the labels of the ticket select different writers: %s. Remove all but one of them", strings.Join(said, ", "))
}

type Model struct {
	Harness  string `json:"harness"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	URL      string `json:"url"`
	Key      string `json:"key"`
}

// levels holds how hard a model can think, for each harness that can say it, weakest first.
var levels = map[string][]string{
	"claude-code": {"low", "medium", "high", "xhigh", "max"},
	"codex":       {"low", "medium", "high", "xhigh", "max", "ultra"},
}

// Levels lists the values that `effort` has with a harness. OpenCode and the stub take none.
func Levels(harness string) []string { return slices.Clone(levels[harness]) }

// CheckEffort says in one sentence why level cannot be the effort of a model with this harness, when allowed are
// the levels that can. No level is always right.
func CheckEffort(harness, level string, allowed []string) error {
	switch {
	case level == "" || slices.Contains(allowed, level):
		return nil
	case len(allowed) == 0:
		return fmt.Errorf("%s takes no effort, so remove this setting", harness)
	}
	return fmt.Errorf("effort %q is no level of %s, which has: %s", level, harness, strings.Join(allowed, ", "))
}

var levelName = regexp.MustCompile(`^[a-z]+$`)

// efforts refuses everything but a plain word before the schema does, because the message of the schema does not
// name the levels. Whether a word is a level depends on the way of the role too, see Problems and ports.Reach.
func efforts(doc any) error {
	top, _ := doc.(map[string]any)
	models, _ := top["models"].(map[string]any)
	for _, role := range slices.Sorted(maps.Keys(models)) {
		m, _ := models[role].(map[string]any)
		v, set := m["effort"]
		if level, ok := v.(string); !set || ok && levelName.MatchString(level) {
			continue
		}
		harness, _ := m["harness"].(string)
		said := fmt.Sprint(v)
		if said == "" {
			said = " " // CheckEffort takes an empty one for no setting
		}
		if err := CheckEffort(harness, said, Levels(harness)); err != nil {
			return fmt.Errorf("factory.yaml: model %s: %w", role, err)
		}
	}
	return nil
}

// chains reads the further models and the effort of each role out of the settings.
func (c *Config) chains(settings []byte) error {
	var in struct {
		Models map[string]struct {
			Models []string `json:"models"`
			Effort string   `json:"effort"`
		} `json:"models"`
	}
	if err := json.Unmarshal(settings, &in); err != nil {
		return err
	}
	c.Further, c.Efforts = map[string][]string{}, map[string]string{}
	for role, m := range in.Models {
		if m.Effort != "" {
			c.Efforts[role] = m.Effort
		}
		if len(m.Models) > 0 {
			c.Further[role] = m.Models
		}
	}
	return nil
}

// Chain returns the names of the models of a role in the order in which failover tries them. All of
// them belong to the provider, the url and the key of the role. It is empty for a role without a model.
func (c *Config) Chain(role string) []string {
	m, ok := c.Models[role]
	if !ok {
		return nil
	}
	return append([]string{m.Model}, c.Further[role]...)
}

// Failover says whether a call goes to the next model of the chain when the first is not available.
func (c *Config) Failover() bool {
	return c.WantsDark() || c.Feature("model_choice").Settings["failover"] == true
}

// SameModels reports whether every role has the same models in both, the further ones and the effort too.
func (c *Config) SameModels(o *Config) bool {
	return maps.Equal(c.Models, o.Models) && maps.EqualFunc(c.Further, o.Further, slices.Equal) && maps.Equal(c.Efforts, o.Efforts)
}

// chainProblems names each model that the reviewer shares with somebody who writes, when one of the two
// has further models. Two single models are compared where the review begins.
func (c *Config) chainProblems(add func(format string, a ...any)) {
	f := c.Feature("review_agent")
	if !f.On {
		return
	}
	reviewer, _ := f.Settings["model"].(string)
	reviewer = cmp.Or(reviewer, "reviewer")
	theirs := c.Chain(reviewer)
	for _, writer := range c.writers() {
		ours := c.Chain(writer)
		if len(ours) < 2 && len(theirs) < 2 || c.Models[writer].Provider != c.Models[reviewer].Provider {
			continue
		}
		for i, name := range theirs {
			if slices.Contains(ours, name) && !slices.Contains(theirs[:i], name) {
				add("The reviewer %q and the writer %q share the model %s/%s, and no model may review its own work.", reviewer, writer, c.Models[writer].Provider, name)
			}
		}
	}
}

// writers returns every role that may write a change: the usual one, and those of labels and profiles.
func (c *Config) writers() []string {
	out := append([]string{"writer"}, slices.Collect(maps.Values(c.Labels()))...)
	for _, name := range c.Profiles() {
		role, _ := c.profiles()[name].(string)
		out = append(out, role)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TesterRole is the role in models that writes tests from the ticket.
const TesterRole = "tester"

// Tester says whether a model writes tests from the ticket before the writer starts.
func (c *Config) Tester() bool {
	f := c.Feature("model_choice")
	return f.On && f.Settings["tester"] == true
}

// testerProblems finds a tester without a model, and one that would judge the work of its own model.
func (c *Config) testerProblems(add func(format string, a ...any)) {
	if !c.Tester() {
		return
	}
	// A program of your own may know the role without an entry in models.
	if _, set := c.Models[TesterRole]; !set && !strings.HasPrefix(c.Way(TesterRole), "exec:") {
		add("Feature model_choice has tester: true, but the role %q is not in models.", TesterRole)
	}
	theirs := c.Chain(TesterRole)
	for _, writer := range c.writers() {
		if c.Models[writer].Provider != c.Models[TesterRole].Provider {
			continue
		}
		ours := c.Chain(writer)
		for i, name := range theirs {
			if slices.Contains(ours, name) && !slices.Contains(theirs[:i], name) {
				add("The tester and the writer %q share the model %s/%s, and no model may test its own work.", writer, c.Models[writer].Provider, name)
			}
		}
	}
}

// Panel holds the settings of the web panel.
type Panel struct {
	Login Login `json:"login"`
}

// Login is the one login of a panel without a login server.
type Login struct {
	User     string `json:"user"`
	Password string `json:"password"` // a reference, never the secret itself
}

// Name is the user name of the login.
func (l Login) Name() string { return cmp.Or(l.User, "admin") }

type Config struct {
	Connections    map[string]Connection `json:"connections"`
	Routes         []Route               `json:"routes"`
	Features       map[string]Feature    `json:"features"`
	Models         map[string]Model      `json:"models"`
	Limits         Limits                `json:"limits"`
	ExtraProtected []string              `json:"extra_protected_classes"`
	Panel          Panel                 `json:"panel"`
	// Further holds the models that a role tries after its first one, in order; see Chain. They stand in
	// models.<role>.models of the file, and apart from Model here, so that two models compare with ==.
	Further map[string][]string `json:"-"`
	// Efforts holds how hard the model of a role thinks. A role without an entry uses the default of its
	// model. It stands in models.<role>.effort of the file, and apart from Model for the same reason.
	Efforts map[string]string `json:"-"`
	// AllowAutoMode says whether a project may merge without earning it first. Without it a file may do
	// so for its own projects, and a file that extends a company file may not.
	AllowAutoMode *bool              `json:"allow_auto_mode"`
	Dir           string             `json:"-"` // folder of the file, base for relative paths
	changed       []string           // settings that come from the changes file
	below         map[string]float64 // the limits of the base of an overlay
	based         int                // how many of Routes come from the base of an overlay; they stand first
	extends       bool               // the file extends another one
	homes         map[string]string  // the folder of a command that comes from the base of an overlay
	Unsafe        bool               `json:"-"` // start flag --unsafe: sandbox, gates and audit may be off
}

// Ports lists features 1 to 13 in order.
var Ports = []string{"intake", "plan", "scheduler", "sandbox", "request", "tests", "review_agent",
	"deeper_checks", "after_merge", "memory", "gates", "audit", "model_choice"}

// Providers add themselves here when the binary starts, see package ports.
var (
	Built    = map[string][]string{"audit": {"builtin"}}
	Trackers []string // connection types that work in from
	Forges   []string // connection types that work in to
	Engines  = []string{"", "builtin"}
	// Can names the switches of a project whose feature is in this version: resolve_conflicts, auto_now.
	Can = map[string]bool{}
)

var alwaysOn = []string{"sandbox", "gates", "audit"}

var protected = []string{"data_deletion", "identity_access", "network_exposure", "secrets",
	"production_database", "factory_policy", "ci_config"}

// Protected returns the built-in protected classes plus those the overlay adds.
func (c *Config) Protected() []string { return append(slices.Clone(protected), c.ExtraProtected...) }

// Folder names the data of route i after what the route connects, so that another route before it in
// the file does not take its finished work, approvals and open requests away.
func (c *Config) Folder(i int) string {
	id := func(r Route) string {
		b, _ := json.Marshal([]any{r.From, r.To.Connection, r.To.Repos})
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:6])
	}
	name, same := id(c.Routes[i]), 0
	for _, r := range c.Routes[:i] {
		if id(r) == name {
			same++
		}
	}
	if same > 0 {
		name = fmt.Sprintf("%s-%d", name, same+1)
	}
	return "route-" + name
}

// Tracker returns the connection that r reads its tickets from, with the place that r names.
func (c *Config) Tracker(r Route) Connection {
	conn := c.Connections[r.From.Connection]
	if r.From.Path != "" {
		conn.Path = r.From.Path
	}
	return conn
}

// Feature applies defaults: what is built is on, what is not built is off, and the three
// features that protect everything else are always on.
func (c *Config) Feature(port string) Feature {
	f, ok := c.Features[port]
	if !ok {
		f.On = slices.Contains(Built[port], "builtin") || slices.Contains(alwaysOn, port)
	}
	if port == "breaker" && c.WantsDark() {
		f.On = true
	}
	if port == "sandbox" && f.Settings["provider"] == nil {
		f.Settings = maps.Clone(f.Settings)
		if f.Settings == nil {
			f.Settings = map[string]any{}
		}
		f.Settings["provider"] = "docker"
	}
	return f
}

// WantsDark says whether any project asks to run without people. The breaker and failover belong to the whole
// factory, so they are on then for every project.
func (c *Config) WantsDark() bool { return slices.ContainsFunc(c.Routes, Route.WantsDark) }

// SideBySide says whether the projects work at the same time and share the places of limits.parallel. One
// project alone has nobody to share them with.
func (c *Config) SideBySide() bool {
	f := c.Feature("scheduler")
	return len(c.Routes) > 1 && f.On && f.Settings["side_by_side"] == true
}

// FeatureOf is Feature for the jobs of one project. A project that asks for the dark runs the scenarios of
// its repos and needs a check for each line of a ticket, whatever the file says about them.
func (c *Config) FeatureOf(port string, r Route) Feature {
	f := c.Feature(port)
	name, on := "", any(true)
	switch port {
	case "tests":
		name = "scenarios"
	case "plan":
		name, on = "coverage", map[string]any{"on": true}
	}
	if name == "" || !r.WantsDark() {
		return f
	}
	if f.Settings = maps.Clone(f.Settings); f.Settings == nil {
		f.Settings = map[string]any{}
	}
	f.Settings[name] = on
	return f
}

// Limits holds the limits by name. No limit is infinity, and the word none in a file. The switch
// scale_parallel is 1 or 0 here, and true or false in a file.
type Limits map[string]float64

const scaleParallel = "scale_parallel"

func (l Limits) MarshalJSON() ([]byte, error) {
	if l == nil { // as a plain map does it, or finished work of an older version loses its print
		return []byte("null"), nil
	}
	out := map[string]any{}
	for name, v := range l {
		if out[name] = contract.Amount(v); name == scaleParallel {
			out[name] = v != 0
		}
	}
	return json.Marshal(out)
}

func (l *Limits) UnmarshalJSON(b []byte) error {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	*l = Limits{}
	for name, raw := range in {
		if name == scaleParallel {
			var on bool
			if err := json.Unmarshal(raw, &on); err != nil {
				return fmt.Errorf("limits.%s: %w", name, err)
			}
			if (*l)[name] = 0; on {
				(*l)[name] = 1
			}
			continue
		}
		var v contract.Amount
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("limits.%s: %w", name, err)
		}
		(*l)[name] = float64(v)
	}
	return nil
}

// ScaleParallel says whether the daily budget lowers the number of jobs at the same time.
func (c *Config) ScaleParallel() bool { return c.Limits[scaleParallel] != 0 }

// WorkerLimits is what one container with a model may use: the planner, the writer or the reviewer.
func (c *Config) WorkerLimits() contract.Limits {
	return contract.Limits{CPU: c.Limit("worker_cpus"), MemoryMB: int(c.Limit("worker_memory_mb")), TimeoutS: 60 * int(c.Limit("worker_minutes")),
		QuietS: 60 * int(c.Limit("worker_quiet_minutes")), USD: contract.Amount(c.Limit("usd_per_run"))}
}

// Peak is the most that one job uses at a time, without the small proxies: its worker, or two checks
// side by side.
func (c *Config) Peak() (cpus, mb float64) {
	return max(c.Limit("worker_cpus"), 2*c.Limit("check_cpus")), max(c.Limit("worker_memory_mb"), 2*c.Limit("check_memory_mb"))
}

// Limit returns a limit, or the default that factory.schema.json documents. A limit without a default,
// such as usd_per_job, is 0 when it is not set.
func (c *Config) Limit(name string) float64 {
	if v, ok := c.Limits[name]; ok {
		return v
	}
	return map[string]float64{"parallel": 4, "open_requests": 10, "repair_rounds": 3, "usd_per_run": 5, "usd_per_day": 20, "usd_per_project_day": math.Inf(1), "transcript_days": 14,
		"worker_cpus": 1, "worker_memory_mb": 1024, "worker_minutes": 10, "worker_quiet_minutes": 0, "check_cpus": 2, "check_memory_mb": 2048, "check_minutes": 10}[name]
}

// MaxRecover is the highest number of tries that a project can set.
const MaxRecover = 5

// Tries says how often a job of r may try again after a failure, all steps together. Auto mode turns
// a switched off recovery on, with the number for all projects.
func (c *Config) Tries(r Route) int {
	if r.Recover != nil && !(r.Alone() && *r.Recover == 0) {
		return *r.Recover
	}
	return int(c.Limit("repair_rounds"))
}

// recovers checks the number of tries of each route before the schema does, because the message of
// the schema does not say what is right.
func recovers(doc any) error {
	top, _ := doc.(map[string]any)
	routes, _ := top["routes"].([]any)
	for i, route := range routes {
		r, _ := route.(map[string]any)
		if v, set := r["recover"]; set {
			if n, ok := number(v); !ok || n != math.Trunc(n) || n < 0 || n > MaxRecover {
				return fmt.Errorf("factory.yaml: recover of route %d must be a whole number from 0 to %d", i+1, MaxRecover)
			}
		}
	}
	return nil
}

// inRepo checks that each file of keep_both is a path as git writes it. Any other spelling would never match.
func (c *Config) inRepo() error {
	for i, r := range c.Routes {
		for _, f := range r.KeepBoth {
			if !filepath.IsLocal(f) || filepath.ToSlash(filepath.Clean(f)) != f || f == "." || strings.Contains(f, "\\") {
				return fmt.Errorf("factory.yaml: keep_both of route %d has %q, which must be the path of a file in the repo, from its root, such as CHANGELOG.md", i+1, f)
			}
		}
	}
	return nil
}

// Load reads and validates the file, with the changes from the panel laid over it. It resolves no
// secret and opens no connection.
func Load(path string, changes ...string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc, err := document(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid YAML: %w", path, err)
	}
	var changed []string
	for _, file := range changes {
		if doc, changed, err = lay(file, doc); err != nil {
			return nil, err
		}
	}
	top, _ := doc.(map[string]any)
	own, _ := top["routes"].([]any)
	homes, below := map[string]string{}, map[string]float64{}
	if doc, err = overlay(path, doc, homes, below); err != nil {
		return nil, err
	}
	if err := recovers(doc); err != nil {
		return nil, err
	}
	if err := deciders(doc); err != nil {
		return nil, err
	}
	if err := efforts(doc); err != nil {
		return nil, err
	}
	if err := contract.ValidateJSON("factory.yaml", proofmill.ConfigSchema, "", doc); err != nil {
		return nil, err
	}
	js, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(js, c); err != nil {
		return nil, err
	}
	if err := c.inRepo(); err != nil {
		return nil, err
	}
	if err := c.chains(js); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	c.Dir, c.homes, c.below, c.changed = filepath.Dir(abs), homes, below, changed
	c.based, c.extends = len(c.Routes)-len(own), top["extends"] != nil
	for name, conn := range c.Connections {
		if conn.CAFile != "" && !filepath.IsAbs(conn.CAFile) {
			conn.CAFile = filepath.Join(c.Dir, conn.CAFile)
			c.Connections[name] = conn
		}
	}
	return c, c.misspelled()
}

// misspelled finds settings of a feature that no builtin provider has. The schema accepts any key
// there, because an external program may have settings of its own.
func (c *Config) misspelled() error {
	var schema struct {
		Properties struct {
			Features struct {
				Properties map[string]struct{ Properties map[string]any }
			}
		}
	}
	if err := json.Unmarshal(proofmill.ConfigSchema, &schema); err != nil {
		return err
	}
	for port, f := range c.Features {
		names := f.Names()
		if port == "model_choice" {
			names = c.Choices()
		}
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "exec:") }) {
			continue
		}
		for k := range f.Settings {
			if _, ok := schema.Properties.Features.Properties[port].Properties[k]; !ok {
				return fmt.Errorf("features.%s has no setting %q", port, k)
			}
		}
	}
	return nil
}

// speaks says which model servers a harness can talk to.
var speaks = map[string][]string{
	"claude-code": {"anthropic", "bedrock", "vertex"},
	"codex":       {"openai", "openai-compatible"},
	"opencode":    {"anthropic", "bedrock", "vertex", "openai", "openai-compatible"},
	"stub":        {"stub"},
}

// Problems returns one sentence for each mistake that needs no network to find.
func (c *Config) Problems() []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	for i, r := range c.Routes {
		n := i + 1
		for _, name := range []string{r.From.Connection, r.To.Connection} {
			if _, ok := c.Connections[name]; !ok {
				add("Route %d uses connection %q, which is not defined.", n, name)
			}
		}
		if from, ok := c.Connections[r.From.Connection]; ok && !slices.Contains(Trackers, from.Type) {
			add("Route %d reads from %s, which this version cannot do yet.", n, from.Type)
		}
		if r.From.Path != "" && c.Connections[r.From.Connection].Type == "file" {
			add("Route %d has a path of its own, but %s reads files: a folder stands in the connection.", n, r.From.Connection)
		}
		if r.From.Path != "" && slices.ContainsFunc(c.Feature("intake").Names(), func(n string) bool { return strings.HasPrefix(n, "exec:") }) {
			add("Route %d has a path of its own, but the external intake only gets the name of the connection.", n)
		}
		if to, ok := c.Connections[r.To.Connection]; ok && !slices.Contains(Forges, to.Type) {
			add("Route %d writes to %s, which this version cannot do yet.", n, to.Type)
		}
		if len(r.To.Order) > 0 && !sameSet(r.To.Order, r.To.Repos) {
			add("Route %d has an order that does not list the same repos as repos.", n)
		}
		if engine, _, _ := strings.Cut(r.Engine, ":"); !slices.Contains(Engines, engine) {
			add("Route %d uses an external engine, which this version cannot do yet.", n)
		}
		if (r.Conflicts() || r.WantsDark()) && !Can["resolve_conflicts"] {
			add("Route %d solves merge conflicts, which this version cannot do yet.", n)
		}
		if r.Orchestrate && !c.Feature("audit").On {
			add("Route %d has orchestrate, which reads the order of the tickets from the audit log, but features.audit is off.", n)
		}
		if r.asksAtOnce() && !Can["auto_now"] {
			add("Route %d merges as soon as everything passes, which this version cannot do yet.", n)
		}
		if r.asksAtOnce() && c.AllowAutoMode != nil && !*c.AllowAutoMode {
			add("Route %d merges as soon as everything passes, but allow_auto_mode is false.", n)
		}
		c.deciderProblems(n, r, add)
		if m, ok := r.Autonomy.(map[string]any); ok {
			for class, l := range m {
				if slices.Contains(c.Protected(), class) && l != "propose" && l != "observe" {
					add("Route %d sets %s to %v, but this class always stays at propose.", n, class, l)
				}
			}
		}
	}
	for _, port := range Ports {
		f := c.Feature(port)
		if !f.On {
			if slices.Contains(alwaysOn, port) && !c.Unsafe {
				add("Feature %s can only be switched off with the start flag --unsafe.", port)
			}
			continue
		}
		for _, name := range f.Names() {
			if key, _, _ := strings.Cut(name, ":"); !slices.Contains(Built[port], key) {
				add("Feature %s is on with provider %q, which this version does not have yet.", port, name)
			}
		}
	}
	c.wayProblems(add)
	c.rolloutProblems(add)
	c.chainProblems(add)
	c.testerProblems(add)
	c.secondProblems(add)
	table := c.Labels()
	for _, label := range slices.Sorted(maps.Keys(table)) {
		if _, ok := c.Models[table[label]]; !ok {
			add("Label %q selects the profile %q, which is not in models.", label, table[label])
		}
	}
	targets, _ := c.Feature("after_merge").Settings["targets"].(map[string]any)
	for _, repo := range slices.Sorted(maps.Keys(targets)) {
		if !slices.ContainsFunc(c.Routes, func(r Route) bool { return slices.Contains(r.To.Repos, repo) }) {
			add("Feature after_merge has targets for %s, but no route leads to this repo.", repo)
		}
		list, _ := targets[repo].([]any)
		for _, x := range list {
			t, _ := x.(map[string]any)
			ref, _ := t["ref"].(string)
			if strings.Contains(ref, "://") && t["kind"] != "pipeline" && !address(ref) {
				add("The target %q of %s is no address that can be asked.", ref, repo)
			}
		}
	}
	for role, m := range c.Models {
		if !slices.Contains(speaks[m.Harness], m.Provider) {
			add("Model %s cannot work: %s does not speak the API of %s.", role, m.Harness, m.Provider)
		}
		if c.Way(role) == "builtin" { // another way may have levels of its own, see ports.Reach
			if err := CheckEffort(m.Harness, c.Efforts[role], Levels(m.Harness)); err != nil {
				add("Model %s cannot work: %v.", role, err)
			}
		}
	}
	return out
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// document reads the one document of a file. A second one would be ignored without a word.
func document(raw []byte) (doc any, err error) {
	d := yaml.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(&doc); err != nil && err != io.EOF {
		return nil, err
	}
	for { // a mark at the end or a comment behind it makes an empty one
		var next any
		if err := d.Decode(&next); err == io.EOF {
			return doc, nil
		} else if err != nil || next != nil {
			return nil, errors.Join(errors.New("it holds more than one document"), err)
		}
	}
}

// Home is the folder in which an external program runs: the one of the file that names it.
func (c *Config) Home(command string) string {
	if dir, ok := c.homes[command]; ok {
		return dir
	}
	return c.Dir
}

// address reports whether a client can ask for ref.
func address(ref string) bool {
	u, err := url.Parse(ref)
	if err != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return u.Port() == "" || err == nil && port > 0 && port < 1<<16
}

// Secret resolves env:NAME, file:/path or exec:command. Errors never contain the value.
func Secret(ref string) (string, error) {
	kind, rest, _ := strings.Cut(ref, ":")
	var v string
	switch kind {
	case "env":
		v = os.Getenv(rest)
	case "file":
		b, err := os.ReadFile(rest)
		if err != nil {
			return "", fmt.Errorf("cannot read secret %s", ref)
		}
		v = string(b)
	case "exec":
		argv := strings.Fields(rest)
		if len(argv) == 0 {
			return "", fmt.Errorf("secret %s has no command", ref)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
		if err != nil {
			return "", fmt.Errorf("secret command %s failed", argv[0])
		}
		v = string(bytes.TrimSpace(b))
	default:
		return "", fmt.Errorf("secret reference must start with env:, file: or exec:")
	}
	if v = strings.TrimSpace(v); v == "" {
		return "", fmt.Errorf("secret %s is empty or not set", ref)
	}
	return v, nil
}
