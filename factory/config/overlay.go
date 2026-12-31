package config

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// basePath is where the reference in extends leads, seen from the file that holds it.
func basePath(path, ref string) string {
	if filepath.IsAbs(ref) {
		return ref
	}
	return filepath.Join(filepath.Dir(path), ref)
}

// guards are the features that hold a change back. An overlay may add to them and change nothing.
var guards = []string{"sandbox", "gates", "audit", "tests", "review_agent", "deeper_checks"}

// repoName is stricter than any forge: a repo must not have a second spelling here.
var repoName = regexp.MustCompile(`^[a-z0-9_-][a-z0-9._-]*(/[a-z0-9_-][a-z0-9._-]*)+$`)

var className = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// overlay merges the file that `extends` names under doc. A company keeps doc in a repo of its own.
// It may add connections, routes, models, checks and protected classes, and it may lower limits.
// Everything that would weaken the base is an error, never a silent repair.
//
// It fills homes with the folders of the programs of the base, and below with its limits.
func overlay(path string, doc any, homes map[string]string, below map[string]float64) (any, error) {
	top, ok := doc.(map[string]any)
	if !ok || top["extends"] == nil {
		return doc, nil // the schema has the last word
	}
	ref, ok := top["extends"].(string)
	if !ok || ref == "" || strings.Contains(ref, "://") {
		return nil, fmt.Errorf("%s: extends must be the path of a file", path)
	}
	ref, err := filepath.Abs(basePath(path, ref))
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(ref)
	if err != nil {
		return nil, fmt.Errorf("%s: extends: %w", path, err)
	}
	lower, err := document(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid YAML: %w", ref, err)
	}
	base, ok := lower.(map[string]any)
	if !ok && lower != nil {
		return nil, fmt.Errorf("%s must be a block of settings", ref)
	}
	if base["extends"] != nil {
		return nil, fmt.Errorf("%s extends another file, and only one level is allowed", ref)
	}
	here, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	base, _ = absolute(base, filepath.Dir(ref), here, "").(map[string]any)
	if base == nil {
		base = map[string]any{}
	}
	programs(base, "", func(command string) { homes[command] = filepath.Dir(ref) })
	if set, ok := base["limits"].(map[string]any); ok {
		for name, v := range set {
			if n, ok := amount(v); ok {
				below[name] = n
			}
		}
	}
	// Both files now name one program with one text.
	top = maps.Clone(top)
	top["features"] = absolute(top["features"], here, here, "")

	var bad []string
	refuse := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }
	section := func(doc map[string]any, key string) map[string]any {
		m, ok := doc[key].(map[string]any)
		if !ok && doc[key] != nil {
			refuse("%s must be a block", key)
		}
		return m
	}
	var used []string
	for _, m := range section(base, "models") {
		m, _ := m.(map[string]any)
		for _, k := range []string{"model", "harness"} {
			s, _ := m[k].(string)
			used = append(used, s)
		}
		further, _ := m["models"].([]any)
		for _, name := range further {
			s, _ := name.(string)
			used = append(used, s)
		}
	}
	out := maps.Clone(base)
	for _, key := range slices.Sorted(maps.Keys(top)) {
		if top[key] == nil {
			continue
		}
		switch key {
		case "extends", "version":
		case "connections", "models":
			out[key] = add(section(base, key), section(top, key), func(name string) {
				refuse("%s.%s is defined in the base and cannot change", key, name)
			})
		case "features":
			out[key] = features(section(base, key), section(top, key), used, slices.Collect(maps.Keys(section(base, "connections"))), refuse)
		case "limits":
			out[key] = limits(section(base, key), section(top, key), refuse)
		case "routes":
			ours, ok := top[key].([]any)
			if !ok {
				refuse("routes must be a list")
			}
			theirs, _ := base[key].([]any)
			out[key] = append(slices.Clone(theirs), ours...)
			engineEnv(base, ours, refuse)
			moreTries(section(base, "limits"), ours, refuse)
			if base["allow_auto_mode"] != true {
				mergesAtOnce(ours, refuse)
			}
		case "allow_auto_mode":
			refuse("allow_auto_mode is a decision of the base")
		case "extra_protected_classes":
			ours, ok := top[key].([]any)
			if !ok {
				refuse("%s must be a list", key)
			}
			for _, c := range ours {
				// "-secrets" or "!secrets" looks like a removal. It would do nothing, so say so.
				if s, _ := c.(string); !className.MatchString(s) {
					refuse("%s only adds classes, and %v is no name of a class", key, c)
				}
			}
			theirs, _ := base[key].([]any)
			out[key] = append(slices.Clone(theirs), ours...)
		case "panel":
			if base[key] != nil && !reflect.DeepEqual(base[key], top[key]) {
				refuse("panel is defined in the base and cannot change")
			}
			out[key] = top[key]
		default:
			out[key] = top[key] // the schema refuses what it does not know
		}
	}
	if out["version"] = top["version"]; base["version"] != nil && !reflect.DeepEqual(base["version"], top["version"]) {
		refuse("version differs from the base")
	}
	sameRepo(out, base, refuse)
	borrowed(base, top, here, refuse)
	if len(bad) > 0 {
		return nil, fmt.Errorf("%s cannot weaken %s: %s", path, ref, strings.Join(bad, "; "))
	}
	return out, nil
}

// engineEnv refuses a new program that would see secrets of the base: sandbox.engine.env reaches
// the engine of every route.
func engineEnv(base map[string]any, routes []any, refuse func(string, ...any)) {
	f, _ := base["features"].(map[string]any)
	s, _ := f["sandbox"].(map[string]any)
	e, _ := s["engine"].(map[string]any)
	if env, _ := e["env"].(map[string]any); len(env) == 0 {
		return
	}
	for _, route := range routes {
		r, _ := route.(map[string]any)
		if engine, _ := r["engine"].(string); strings.HasPrefix(engine, "exec:") {
			refuse("the engine %s of a route would get sandbox.engine.env of the base", engine)
		}
	}
}

// borrowed refuses a secret of the base at another place of the overlay: the base gives each secret
// to one server or program, and the overlay would send it somewhere else. It finds a reference in
// plain sight, not a command that hides one: whoever may write commands is trusted.
func borrowed(base, top map[string]any, here string, refuse func(string, ...any)) {
	theirs := map[string]string{}
	secrets(base, "", "", func(at, ref string) { theirs[at] = ref })
	secrets(top, "", "", func(at, ref string) {
		if file, ok := strings.CutPrefix(ref, "file:"); ok && !filepath.IsAbs(file) {
			ref = "file:" + filepath.Join(here, file)
		}
		if theirs[at] == ref {
			return
		}
		for _, x := range theirs {
			kind, value, _ := strings.Cut(x, ":")
			names := []string{strings.TrimPrefix(ref, "file:")}
			if command, ok := strings.CutPrefix(ref, "exec:"); ok {
				names = words.Split(command, -1)
			}
			if x == ref || strings.HasPrefix(ref, "exec:") && slices.Contains(names, value) ||
				kind == "file" && !strings.HasPrefix(ref, "env:") && slices.ContainsFunc(names, func(n string) bool { return sameFile(here, n, value) }) {
				refuse("%s uses a secret of the base", at)
				return
			}
		}
	})
}

// sameFile sees through links and through capital letters where the disk ignores them.
func sameFile(here, name, secret string) bool {
	if !filepath.IsAbs(name) {
		name = filepath.Join(here, name)
	}
	a, errA := os.Stat(name)
	b, errB := os.Stat(secret)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// programs calls found for every command of a provider or an engine.
func programs(v any, key string, found func(command string)) {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if key == "roles" || k == "programs" {
				k = "provider" // of one role, or one that people can choose
			}
			programs(x, k, found)
		}
	case []any:
		for _, x := range v {
			programs(x, key, found)
		}
	case string:
		if (key == "provider" || key == "engine") && strings.HasPrefix(v, "exec:") {
			found(v)
		}
	}
}

// words cuts a command at everything that is not part of a name or a path.
var words = regexp.MustCompile(`[^A-Za-z0-9_./-]+`)

// secrets calls found for every reference to a secret, in a fixed order.
func secrets(v any, at, key string, found func(at, ref string)) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			secrets(v[k], strings.TrimPrefix(at+"."+k, "."), k, found)
		}
	case []any:
		for i, x := range v {
			secrets(x, fmt.Sprintf("%s.%d", at, i), key, found)
		}
	case string:
		kind, _, ok := strings.Cut(v, ":")
		if ok && key != "provider" && key != "engine" && slices.Contains([]string{"env", "file", "exec"}, kind) {
			found(at, strings.Join(strings.Fields(v), " "))
		}
	}
}

func add(base, ours map[string]any, clash func(string)) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	for _, name := range slices.Sorted(maps.Keys(ours)) {
		if old, ok := base[name]; ok && !reflect.DeepEqual(old, ours[name]) {
			clash(name)
		}
		out[name] = ours[name]
	}
	return out
}

// features adds the blocks of the overlay. used holds the models and harnesses of the base, and
// trackers its connections.
func features(base, ours map[string]any, used, trackers []string, refuse func(string, ...any)) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	for _, port := range slices.Sorted(maps.Keys(ours)) {
		mine, ok := ours[port].(map[string]any)
		if !ok {
			refuse("features.%s must be a block", port)
			continue
		}
		old, _ := base[port].(map[string]any)
		guard := slices.Contains(guards, port)
		// Compare with what the base does, so that its defaults count too.
		c := &Config{Features: map[string]Feature{}}
		if old != nil {
			on, _ := old["on"].(bool)
			c.Features[port] = Feature{On: on, Settings: old}
		}
		was := c.Feature(port)
		if on, ok := mine["on"].(bool); ok && !on && was.On {
			refuse("features.%s is on in the base and cannot be switched off", port)
		}
		merged := maps.Clone(old)
		if merged == nil {
			merged = map[string]any{}
		}
		for _, key := range slices.Sorted(maps.Keys(mine)) {
			before, set := old[key]
			switch {
			case key == "on":
			case key == "provider":
				names := Feature{Settings: mine}.Names()
				for _, name := range was.Names() {
					// The built-in gates and log always work next to an external one.
					always := name == "builtin" && (port == "gates" || port == "audit")
					if was.On && !always && !slices.Contains(names, name) {
						refuse("features.%s must keep the provider %s", port, name)
					}
				}
				if env, _ := old["env"].(map[string]any); len(env) > 0 {
					for _, name := range names {
						if strings.HasPrefix(name, "exec:") && !slices.Contains(was.Names(), name) {
							refuse("features.%s.env of the base would reach %s", port, name)
						}
					}
				}
			case port == "model_choice" && key == "roles" && was.On && !set:
				own, _ := mine[key].(map[string]any)
				for _, role := range slices.Sorted(maps.Keys(own)) {
					if name, _ := own[role].(string); !slices.Contains(was.Names(), name) {
						refuse("features.model_choice.roles.%s must keep the provider %s", role, strings.Join(was.Names(), ", "))
					}
				}
			case set && !reflect.DeepEqual(before, mine[key]):
				refuse("features.%s.%s is set in the base and cannot change", port, key)
			case set || !was.On:
			case key == "env":
				// For a program that the overlay adds. One of the base must not get another setup.
				if slices.ContainsFunc(was.Names(), func(n string) bool { return strings.HasPrefix(n, "exec:") }) {
					refuse("features.%s.env would reach a program of the base", port)
				}
			case port == "model_choice" && (key == "prices" || key == "images"):
				// For models and harnesses that only the overlay uses.
				names, _ := mine[key].(map[string]any)
				for name := range names {
					if slices.Contains(used, name) {
						refuse("features.%s.%s.%s is about a model that the base uses", port, key, name)
					}
				}
				if old != nil {
					refuse("features.%s.%s is not set in the base, which sets up this feature", port, key)
				}
			case port == "intake" && key == "statuses":
				names, _ := mine[key].(map[string]any)
				for name := range names {
					if slices.Contains(trackers, name) {
						refuse("features.%s.%s.%s is a connection of the base and cannot change", port, key, name)
					}
				}
				if old != nil {
					refuse("features.%s.%s is not set in the base, which sets up this feature", port, key)
				}
			case guard || old != nil:
				refuse("features.%s.%s is not set in the base, and an overlay cannot tune a feature that the base sets up or that guards changes", port, key)
			}
			merged[key] = mine[key]
		}
		out[port] = merged
	}
	return out
}

// moreTries refuses a route that tries more often than the base lets a job try. Without this rule,
// recover would be a way around limits.repair_rounds, which can only go down.
func moreTries(base map[string]any, ours []any, refuse func(string, ...any)) {
	most := numbers(base).Limit("repair_rounds")
	for _, route := range ours {
		r, _ := route.(map[string]any)
		if n, ok := number(r["recover"]); ok && n > most {
			refuse("recover is %v in a route, and limits.repair_rounds of the base allows %v", n, most)
		}
	}
}

// mergesAtOnce refuses a route that merges without earning it first. The company file has to allow it,
// so that one which was written before this could be done does not allow it by its silence.
func mergesAtOnce(ours []any, refuse func(string, ...any)) {
	for _, route := range ours {
		r, _ := route.(map[string]any)
		on, _ := r["auto_mode"].(bool)
		mode, _ := r["mode"].(string)
		if (Route{AutoMode: on, Mode: mode, Autonomy: r["autonomy"]}).asksAtOnce() {
			refuse("a route merges as soon as everything passes, and the base does not set allow_auto_mode")
		}
		if len(whoOf(r["who_decides"])) > 0 {
			refuse("a route lets a second review decide, and the base does not set allow_auto_mode")
		}
	}
}

// numbers makes a config that knows the limits of a file, and the default of the others.
func numbers(limits map[string]any) *Config {
	c := &Config{Limits: map[string]float64{}}
	for name, v := range limits {
		if n, ok := amount(v); ok {
			c.Limits[name] = n
		}
	}
	return c
}

func limits(base, ours map[string]any, refuse func(string, ...any)) map[string]any {
	c := numbers(base)
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	for _, name := range slices.Sorted(maps.Keys(ours)) {
		// Not a number, or no such limit: the schema refuses it.
		n, ok := amount(ours[name])
		switch name {
		case scaleParallel:
			if base[name] == true && ours[name] == false {
				refuse("limits.%s is on in the base and cannot be switched off", name)
			}
		case "usd_per_job": // a higher price means fewer jobs, and without a price of the base any price does
			if was, set := c.Limits[name]; ok && set && n < was {
				refuse("limits.%s is %v in the base and can only go up", name, was)
			}
		default:
			if ok && !(n <= c.Limit(name)) {
				refuse("limits.%s is %v in the base and can only go down", name, c.Limit(name))
			}
		}
		out[name] = ours[name]
	}
	return out
}

// amount reads a limit. The word none is no limit, so it is above every number.
func amount(v any) (float64, bool) {
	if v == "none" {
		return math.Inf(1), true
	}
	return number(v)
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// sameRepo refuses a second route to a repo of the base: it could bring a higher autonomy or fewer
// packs. Only the name counts, because one server can have many addresses.
func sameRepo(out, base map[string]any, refuse func(string, ...any)) {
	theirs, _ := base["routes"].([]any)
	all, _ := out["routes"].([]any)
	var taken []string
	for i, route := range all {
		r, _ := route.(map[string]any)
		to, _ := r["to"].(map[string]any)
		repos, _ := to["repos"].([]any)
		for _, repo := range repos {
			name := strings.ToLower(fmt.Sprint(repo))
			switch {
			case i < len(theirs):
				taken = append(taken, strings.TrimSuffix(strings.Trim(name, "/ "), ".git"))
			case !repoName.MatchString(name) || strings.HasSuffix(name, ".git"):
				refuse("%q must be the plain name of a repo, like owner/name", repo)
			case slices.Contains(taken, name):
				refuse("the base already has a route to %s", name)
			}
		}
	}
}

// absolute makes the paths of the base independent of the folder of the overlay: `path` and
// `ca_file`, every file: reference, every text that starts with ./ or ../, and every such word of an exec: command.
//
// A command is cut at spaces. A provider and an engine run in here, the folder of the overlay, so
// their words are written from there when the full path has a space.
// ponytail: a space below the folder that both files share still breaks a ./ word of the base
func absolute(v any, dir, here, key string) any {
	local := func(s string) string {
		if s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
			return filepath.Join(dir, s)
		}
		return s
	}
	switch v := v.(type) {
	case map[string]any:
		kind, _ := v["type"].(string)
		for k := range v {
			if k == "path" && (kind != "" && kind != "file" || v["connection"] != nil) {
				continue // the project of a tracker, not a folder
			}
			v[k] = absolute(v[k], dir, here, k)
		}
		return v
	case []any:
		for i := range v {
			v[i] = absolute(v[i], dir, here, key)
		}
		return v
	case string:
		if (key == "path" || key == "ca_file") && v != "" && !filepath.IsAbs(v) {
			return filepath.Join(dir, v)
		}
		if command, ok := strings.CutPrefix(v, "exec:"); ok {
			words := strings.Fields(command)
			for i := range words {
				word := local(words[i])
				// Not for a secret: its command runs in the folder of whoever started us.
				if word != words[i] && strings.ContainsAny(word, " \t") && (key == "provider" || key == "engine") {
					if rel, err := filepath.Rel(here, word); err == nil {
						if word = rel; !strings.HasPrefix(rel, "../") {
							word = "./" + rel
						}
					}
				}
				words[i] = word
			}
			return "exec:" + strings.Join(words, " ")
		}
		// A secret file. The word may have no ./, but only a reference starts like this.
		if file, ok := strings.CutPrefix(v, "file:"); ok && file != "" && !filepath.IsAbs(file) {
			return "file:" + filepath.Join(dir, file)
		}
		return local(v)
	}
	return v
}
