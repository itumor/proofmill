package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ChangesFile holds what the panel changed where it cannot write factory.yaml: models, the ways to
// reach them, limits and the automation of a project,
// such as in Kubernetes. Every command lays it over factory.yaml.
func ChangesFile(data string) string { return filepath.Join(data, "changes.yaml") }

// Range is what people may set a limit to in the panel. The file itself has no upper end.
type Range struct {
	Name, Text string
	Whole      bool
	Min, Max   float64
	None       bool // no limit is a choice
}

// Ranges lists the limits in the order in which people read them.
var Ranges = []Range{
	{"parallel", "Jobs at the same time", true, 1, 1000, true},
	{"open_requests", "Open requests", true, 1, 1000, true},
	{"repair_rounds", "Repair rounds", true, 0, 100, false}, // a change that can never pass would go round for ever
	{"usd_per_run", "US dollars for each run", false, 0, 100_000, true},
	{"usd_per_day", "US dollars for each day", false, 0, 1_000_000, true},
	{"usd_per_project_day", "US dollars for each project for each day", false, 0, 1_000_000, false}, // an empty field is no limit already
	{"worker_cpus", "CPUs of a worker", false, 0.1, 256, false},
	{"worker_memory_mb", "Memory of a worker in MB", true, 256, 1_048_576, false},
	{"worker_minutes", "Minutes of a worker", true, 1, 480, false},
	{"worker_quiet_minutes", "Minutes without a word of a worker", true, 0, 480, false},
	{"check_cpus", "CPUs of a check", false, 0.1, 256, false},
	{"check_memory_mb", "Memory of a check in MB", true, 256, 1_048_576, false},
	{"check_minutes", "Minutes of a check", true, 1, 480, false},
	{"transcript_days", "Days to keep transcripts", true, 0, 3650, false},
}

// Wrong says in one sentence which values the limit takes.
func (r Range) Wrong() error {
	kind := "number"
	if r.Whole {
		kind = "whole number"
	}
	or := ""
	if r.None {
		or = ", or no limit"
	}
	return fmt.Errorf("%s: this must be a %s from %v to %.0f%s", r.Text, kind, r.Min, r.Max, or)
}

// Changed names the settings that come from the changes file, such as limits.parallel.
func (c *Config) Changed() []string { return c.changed }

// Own returns a limit that this installation sets itself, and not its company file.
func (c *Config) Own(name string) (float64, bool) {
	v, ok := c.Limits[name]
	if low, set := c.below[name]; set && low == v {
		return 0, false
	}
	return v, ok
}

// Default is what a limit is when this installation does not set it.
func (c *Config) Default(name string) float64 {
	return (&Config{Limits: c.below}).Limit(name)
}

// Pairs lists the harness and provider pairs that work together, for people to choose from.
func Pairs() (out [][2]string) {
	for _, h := range slices.Sorted(maps.Keys(speaks)) {
		for _, p := range speaks[h] {
			if h != "stub" {
				out = append(out, [2]string{h, p})
			}
		}
	}
	return out
}

// lay puts the changes over the settings, before a company file is merged under them. So the rules of
// a company file hold for the changes too. Null takes a setting away.
func lay(file string, doc any) (any, []string, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	over, err := document(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s is not valid YAML: %w", file, err)
	}
	top, ok := doc.(map[string]any)
	if !ok || over == nil {
		return doc, nil, nil // the schema has the last word
	}
	mine, ok := over.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%s must be a block of settings", file)
	}
	out, changed := maps.Clone(top), []string{}
	for _, key := range slices.Sorted(maps.Keys(mine)) {
		values, ok := mine[key].(map[string]any)
		if key == "automation" && ok {
			routes, names, err := automate(file, top["routes"], values)
			if err != nil {
				return nil, nil, err
			}
			out["routes"], changed = routes, append(changed, names...)
			continue
		}
		before, was := top[key].(map[string]any)
		if key != "models" && key != "limits" && key != "ways" || !ok || !was && top[key] != nil {
			return nil, nil, fmt.Errorf("%s: %s cannot change here, only entries of models, ways, limits and automation", file, key)
		}
		if key == "ways" {
			if err := layWays(out, values); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", file, err)
			}
			for _, role := range slices.Sorted(maps.Keys(values)) {
				changed = append(changed, key+"."+role)
			}
			continue
		}
		all := map[string]any{} // a copy, because two places of the file may share one block
		maps.Copy(all, before)
		for _, name := range slices.Sorted(maps.Keys(values)) {
			changed = append(changed, key+"."+name)
			if values[name] == nil {
				delete(all, name)
				continue
			}
			if key == "models" {
				// Whoever can write the data folder must not start a program or read a file with it.
				if ref := keyOf(values[name]); ref != "" && !ownVariable.MatchString(ref) && !slices.ContainsFunc(slices.Collect(maps.Values(before)), func(m any) bool { return keyOf(m) == ref }) {
					return nil, nil, fmt.Errorf("%s: %w", file, errVariable)
				}
			}
			all[name] = values[name]
		}
		if out[key] = all; len(all) == 0 {
			delete(out, key)
		}
	}
	return out, changed, nil
}

// automate sets the switches of the projects that values names by their folder.
func automate(file string, routes any, values map[string]any) (out []any, changed []string, err error) {
	list, _ := routes.([]any)
	out = slices.Clone(list)
	names, err := folders(list)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		i := slices.Index(names, name)
		set, ok := values[name].(map[string]any)
		if i < 0 {
			return nil, nil, fmt.Errorf("%s: automation names a project that factory.yaml does not have any more", file)
		} else if !ok {
			return nil, nil, fmt.Errorf("%s: automation.%s must be a block of settings", file, name)
		}
		route, _ := list[i].(map[string]any)
		route = maps.Clone(route)
		for key, v := range set {
			if !slices.Contains(switches, key) {
				return nil, nil, fmt.Errorf("%s: %s of a project cannot change here", file, key)
			}
			if route[key] = v; v == nil {
				delete(route, key)
			}
		}
		out[i], changed = route, append(changed, "automation."+name)
	}
	return out, changed, nil
}

func keyOf(model any) string {
	m, _ := model.(map[string]any)
	if m["key"] == nil {
		return ""
	}
	return fmt.Sprint(m["key"])
}

// EditLimits sets the limits of this installation. A limit that is not in want goes back to its
// default. changes names the changes file.
func EditLimits(file, revision string, want map[string]float64, changes ...string) (*Draft, error) {
	return tune(file, revision, changes, func(old *Config) (delta, error) {
		limits := map[string]any{}
		for _, r := range Ranges {
			v, set := want[r.Name]
			was, had := old.Own(r.Name)
			switch {
			case set == had && v == was:
			case !set:
				limits[r.Name] = nil
			case r.None && math.IsInf(v, 1):
				limits[r.Name] = "none"
			case !(v >= r.Min && v <= r.Max) || r.Whole && v != float64(int(v)):
				return nil, r.Wrong()
			default:
				limits[r.Name] = v
			}
		}
		for name := range want {
			if !slices.ContainsFunc(Ranges, func(r Range) bool { return r.Name == name }) {
				return nil, fmt.Errorf("there is no limit %q", name)
			}
		}
		return delta{"limits": limits}, nil
	})
}

// EditModels sets the model of every role. A role that is not in want has no model afterwards. Each role keeps
// its further models and its effort.
func EditModels(file, revision string, want map[string]Model, changes ...string) (*Draft, error) {
	return editModels(file, revision, want, nil, changes)
}

// EditEfforts is EditModels that also sets how hard each model thinks. A role that is not in efforts uses the
// default of its model afterwards.
func EditEfforts(file, revision string, want map[string]Model, efforts map[string]string, changes ...string) (*Draft, error) {
	return editModels(file, revision, want, func(role string) string { return efforts[role] }, changes)
}

func editModels(file, revision string, want map[string]Model, effort func(role string) string, changes []string) (*Draft, error) {
	return tune(file, revision, changes, func(old *Config) (delta, error) {
		models := map[string]any{}
		for _, role := range slices.Sorted(maps.Keys(want)) {
			m, was := want[role], old.Models[role]
			level := old.Efforts[role]
			if effort != nil {
				level = effort(role)
			}
			if m == was && level == old.Efforts[role] {
				continue
			}
			allowed := Levels(m.Harness)
			if old.Way(role) != "builtin" && levelName.MatchString(level) {
				allowed = []string{level} // the way may have levels of its own, and ports.CheckEffort knows them
			}
			if err := CheckEffort(m.Harness, level, allowed); err != nil {
				return nil, fmt.Errorf("%s: %w", role, err)
			}
			if err := old.safeModel(role, was, m, want); err != nil {
				return nil, fmt.Errorf("%s: %w", role, err)
			}
			models[role] = old.block(role, m, level)
		}
		for role := range old.Models {
			if _, ok := want[role]; !ok {
				models[role] = nil
			}
		}
		if f := old.Feature("review_agent"); f.On && slices.Equal(f.Names(), []string{"builtin"}) {
			role, _ := f.Settings["model"].(string)
			role = cmp.Or(role, "reviewer")
			same := func(models map[string]Model) bool {
				w, r := models["writer"], models[role]
				return w.Model != "" && w.Provider == r.Provider && w.Model == r.Model
			}
			if same(want) && !same(old.Models) {
				return nil, fmt.Errorf("the %s needs another model than the writer, or no review can pass", role)
			}
		}
		return delta{"models": models}, nil
	})
}

var (
	errVariable = errors.New("the key must be the name of a variable that starts with PROOFMILL_, such as PROOFMILL_MODEL_KEY")
	modelName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,199}$`)
	roleName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)
)

// safeModel keeps the key of a model at the server that it belongs to. want holds the models of all
// roles as they will be.
func (c *Config) safeModel(role string, before, to Model, want map[string]Model) error {
	switch {
	case !roleName.MatchString(role):
		return errors.New("the name of a role has up to 40 letters, digits, - and _")
	case !slices.Contains(speaks[to.Harness], to.Provider):
		return fmt.Errorf("%s does not speak the API of %s", to.Harness, to.Provider)
	case to.Harness == "stub" && before.Harness != "stub":
		return errors.New("the stub is only for tests")
	case to.Model != before.Model && !modelName.MatchString(to.Model):
		return errors.New("the name of the model is missing, or it has a character that no model name has")
	case to.URL == "" && slices.Contains([]string{"openai-compatible", "bedrock", "vertex"}, to.Provider):
		return fmt.Errorf("%s needs the address of the model server", to.Provider)
	}
	if to.URL != "" && (to.URL != before.URL || to.Key != before.Key) {
		u, err := url.Parse(to.URL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
			return errors.New("the address must look like https://models.example.com/v1, without a login in it")
		}
		ip := net.ParseIP(u.Hostname())
		if to.Key != "" && u.Scheme != "https" && u.Hostname() != "localhost" && !(ip != nil && ip.IsLoopback()) {
			return errors.New("the address must start with https://, because the key goes there")
		}
	}
	if to.Key == "" || to.Key == before.Key && to.server() == before.server() {
		return nil
	}
	known := slices.ContainsFunc(slices.Collect(maps.Values(c.Models)), func(m Model) bool { return m.Key == to.Key })
	if !known && !ownVariable.MatchString(to.Key) {
		return errVariable
	}
	for _, all := range []map[string]Model{c.Models, want} {
		for _, other := range slices.Sorted(maps.Keys(all)) {
			if m := all[other]; m.Key == to.Key && m.server() != to.server() {
				return fmt.Errorf("the key in this variable belongs to %s and must not go to %s, so use a variable of its own", cmp.Or(m.Home(), "another server"), cmp.Or(to.Home(), "another server"))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		if c.Connections[name].Token == to.Key {
			return fmt.Errorf("this variable holds the token of the connection %s, and it must not go to a model server", name)
		}
	}
	if name := c.approves(to.Key); name != "" {
		return fmt.Errorf("this variable holds the token of the second account of the connection %s, and it must not go to a model server", name)
	}
	if c.inFeature(to.Key) {
		return errors.New("a feature uses this variable already, and it must not go to a model server")
	}
	return nil
}

func (m Model) address() string {
	return cmp.Or(m.URL, map[string]string{"anthropic": "https://api.anthropic.com", "openai": "https://api.openai.com/v1"}[m.Provider])
}

// server is where the key of m goes.
func (m Model) server() string { return home(Connection{Type: m.Provider, URL: m.address()}) }

// Home is the server to which the key of m goes, for people.
func (m Model) Home() string { return Connection{URL: m.address()}.Home() }

// delta holds what changes in models, limits and ways, by name. Null takes an entry away.
type delta map[string]map[string]any

// tune changes models, ways and limits, in factory.yaml or, where nobody can write it, in the changes file.
func tune(file, revision string, changes []string, edit func(old *Config) (delta, error)) (*Draft, error) {
	var now delta
	var d *Draft
	var err error
	if len(changes) > 0 && (exists(changes[0]) || !writable(file)) {
		d, err = change(file, revision, changes[0], func(old *Config, _ map[string]any) (delta, error) {
			now, err = edit(old)
			return now, err
		})
	} else {
		d, err = draft(file, revision, changes, func(top *yaml.Node, old *Config) error {
			if now, err = edit(old); err != nil {
				return err
			}
			putWays(top, old, now["ways"])
			for _, key := range []string{"models", "limits"} {
				if len(now[key]) == 0 {
					continue
				}
				all := section(top, key)
				for _, name := range slices.Sorted(maps.Keys(now[key])) {
					switch v := now[key][name].(type) {
					case nil:
						put(all, name, nil)
					case float64:
						put(all, name, figure(v))
					case string:
						put(all, name, text(v))
					case map[string]any:
						m := section(all, name)
						for _, k := range []string{"harness", "provider", "model", "url", "key", "effort"} {
							s, _ := v[k].(string)
							put(m, k, text(s))
						}
					}
				}
				if len(all.Content) == 0 {
					put(top, key, nil)
				}
			}
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	models, limits, ways := now["models"], now["limits"], now["ways"]
	// Nothing else may change, whatever YAML can do.
	for _, r := range Ranges {
		if _, asked := limits[r.Name]; !asked && d.Old.Limit(r.Name) != d.New.Limit(r.Name) {
			return nil, errByHand
		}
	}
	for _, c := range []*Config{d.Old, d.New} {
		for role := range c.Models {
			if _, asked := models[role]; !asked && (d.Old.Models[role] != d.New.Models[role] || d.Old.Efforts[role] != d.New.Efforts[role] || !slices.Equal(d.Old.Further[role], d.New.Further[role])) {
				return nil, errByHand
			}
		}
	}
	for name, v := range limits {
		if got, _ := amount(v); v != nil && d.New.Limits[name] != got {
			return nil, errByHand
		}
	}
	for role, v := range models {
		got, there := d.New.Models[role]
		if v == nil && there {
			return nil, fmt.Errorf("the company file sets the %s, so it cannot be empty here", role)
		}
		if there != (v != nil) || there && !equal(d.New.block(role, got, d.New.Efforts[role]), v) {
			return nil, errByHand
		}
	}
	is, was := d.New.Ways(), d.Old.Ways()
	for _, all := range []map[string]string{is, was} {
		for role := range all {
			want, asked := ways[role]
			if name, _ := want.(string); asked && is[role] != name || !asked && is[role] != was[role] {
				return nil, errByHand
			}
		}
	}
	other := func(c *Config) any { return []any{c.Connections, c.Routes, besidesWays(c), c.ExtraProtected, c.Panel} }
	if !equal(other(d.Old), other(d.New)) {
		return nil, errByHand
	}
	return d, nil
}

// block is m with its effort as the file has it for role, without empty settings. The panel does not change the further
// models, so they are those of c.
func (c *Config) block(role string, m Model, effort string) map[string]any {
	out := map[string]any{}
	for k, v := range map[string]string{"harness": m.Harness, "provider": m.Provider, "model": m.Model, "url": m.URL, "key": m.Key, "effort": effort} {
		if v != "" {
			out[k] = v
		}
	}
	if more := c.Further[role]; len(more) > 0 {
		out["models"] = more
	}
	return out
}

const heading = "# Settings that somebody changed in the panel. They win over factory.yaml.\n# To go back to factory.yaml, use the setup page or remove this file.\n"

// change writes the changes file. It keeps only what differs from factory.yaml.
func change(file, revision, changes string, edit func(old *Config, top map[string]any) (delta, error)) (*Draft, error) {
	d := &Draft{file: changes, Apart: true}
	if now, err := Revision(file, changes); err != nil {
		return nil, err
	} else if now != revision {
		return nil, ErrChanged
	}
	var err error
	if d.raw, err = os.ReadFile(changes); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if d.Old, err = Load(file, changes); err != nil {
		return nil, errors.New("the settings have a mistake already, so correct it first or go back to factory.yaml")
	}
	all := map[string]map[string]any{}
	if err := yaml.Unmarshal(d.raw, &all); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	doc, err := document(raw)
	if err != nil {
		return nil, err
	}
	top, _ := doc.(map[string]any)
	now, err := edit(d.Old, top)
	if err != nil {
		return nil, err
	}
	for key, changed := range now {
		plain, _ := top[key].(map[string]any)
		if key == "ways" {
			features, _ := top["features"].(map[string]any)
			block, _ := features["model_choice"].(map[string]any)
			plain, _ = block["roles"].(map[string]any)
			plain = maps.Clone(plain)
			if plain == nil {
				plain = map[string]any{}
			}
			plain[EveryRole] = Feature{Settings: block}.Names()[0]
		}
		if all[key] == nil {
			all[key] = map[string]any{}
		}
		for name, v := range changed {
			was, there := plain[name]
			if v == nil && !there || v != nil && equal(v, was) {
				delete(all[key], name) // as in factory.yaml
			} else {
				all[key][name] = v
			}
		}
		if len(all[key]) == 0 {
			delete(all, key)
		}
	}
	if len(all) > 0 {
		b, err := yaml.Marshal(all)
		if err != nil {
			return nil, err
		}
		d.now = append([]byte(heading), b...)
	}
	if err := os.MkdirAll(filepath.Dir(changes), 0o700); err != nil {
		return nil, err
	}
	name, err := d.beside()
	if err != nil {
		return nil, err
	}
	defer os.Remove(name)
	if d.New, err = Load(file, name); err != nil {
		return nil, errors.New(strings.NewReplacer(name, "the change", file, "factory.yaml").Replace(err.Error()))
	}
	return d, d.worse()
}

// DropChanges goes back to factory.yaml. Old is nil when the changes have a mistake.
func DropChanges(file, revision, changes string) (*Draft, error) {
	d := &Draft{file: changes, Apart: true}
	now, err := Revision(file, changes)
	if err != nil {
		return nil, err
	}
	if d.raw, err = os.ReadFile(changes); errors.Is(err, os.ErrNotExist) || now != revision {
		return nil, ErrChanged
	} else if err != nil {
		return nil, err
	}
	if d.New, err = Load(file); err != nil {
		return nil, errors.New("factory.yaml has a mistake itself, so correct it first")
	}
	d.Old, _ = Load(file, changes)
	return d, nil
}

func exists(file string) bool { _, err := os.Stat(file); return err == nil }

// writable reports whether the panel can put a new file in the place of this one.
func writable(file string) bool {
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return false
	}
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	f.Close()
	if f, err = os.CreateTemp(filepath.Dir(file), ".factory-*.yaml"); err != nil {
		return false
	}
	f.Close()
	return os.Remove(f.Name()) == nil
}

func figure(v float64) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(v, 'f', -1, 64)}
	if !bytes.ContainsRune([]byte(n.Value), '.') {
		n.Tag = "!!int"
	}
	return n
}
