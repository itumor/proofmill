package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// A way is a provider of the feature model_choice: how a role reaches its model. The feature names one
// for all roles in `provider`, and others for single roles in `roles`.

// EveryRole stands for all roles without a way of their own, in the forms and in the changes file.
const EveryRole = "*"

// Way names the provider that role reaches its model with.
func (c *Config) Way(role string) string {
	f := c.Feature("model_choice")
	if own, _ := f.Settings["roles"].(map[string]any); role != EveryRole {
		if name, _ := own[role].(string); name != "" {
			return name
		}
	}
	return f.Names()[0]
}

// ErrProfile says that a plan names a profile that the settings do not offer.
var ErrProfile = errors.New("which model_choice.profiles does not offer")

func (c *Config) profiles() map[string]any {
	all, _ := c.Feature("model_choice").Settings["profiles"].(map[string]any)
	return all
}

// Profiles lists the names that a plan may choose.
func (c *Config) Profiles() []string { return slices.Sorted(maps.Keys(c.profiles())) }

// ProfileRole returns the role in models that the writer of a plan with this profile uses. Without a
// name it is the writer. The name is only a proposal of the plan, so nothing outside the settings counts.
func (c *Config) ProfileRole(name string) (string, error) {
	if name == "" {
		return "writer", nil
	}
	v, ok := c.profiles()[name]
	if !ok {
		return "", fmt.Errorf("the plan names profile %q, %w", name, ErrProfile)
	}
	role, _ := v.(string)
	if _, ok := c.Models[role]; !ok {
		return "", fmt.Errorf("the plan names profile %q, %w: its role %q is not in models", name, ErrProfile, role)
	}
	return role, nil
}

// Ways returns every way that is in use, by role and for EveryRole.
func (c *Config) Ways() map[string]string {
	out := map[string]string{EveryRole: c.Way(EveryRole)}
	own, _ := c.Feature("model_choice").Settings["roles"].(map[string]any)
	for role := range own {
		out[role] = c.Way(role)
	}
	return out
}

// Choices lists the ways that people can choose: those in this program and the external ones that the
// settings name.
func (c *Config) Choices() []string {
	out := slices.DeleteFunc(slices.Clone(Built["model_choice"]), func(n string) bool { return n == "exec" })
	slices.Sort(out)
	if i := slices.Index(out, "builtin"); i > 0 {
		out = append([]string{"builtin"}, slices.Delete(out, i, i+1)...)
	}
	more := listed(c.Feature("model_choice").Settings["programs"])
	more = append(more, slices.Collect(maps.Values(c.Ways()))...)
	slices.Sort(more)
	for _, name := range more {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func listed(v any) (out []string) {
	all, _ := v.([]any)
	for _, x := range all {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// wayProblems finds what is wrong with the ways without asking them.
func (c *Config) wayProblems(add func(format string, a ...any)) {
	if len(c.Feature("model_choice").Names()) > 1 {
		add("Feature model_choice takes one provider. For a single role, name another one in model_choice.roles.")
	}
	ways := c.Ways()
	for _, role := range slices.Sorted(maps.Keys(ways)) {
		if key, _, _ := strings.Cut(ways[role], ":"); role != EveryRole && !slices.Contains(Built["model_choice"], key) {
			add("The %s reaches its model with %q, which this version does not have.", role, ways[role])
		}
	}
	profiles := c.profiles()
	for _, name := range c.Profiles() {
		role, _ := profiles[name].(string)
		if _, ok := c.Models[role]; !ok {
			add("Profile %s in model_choice.profiles uses the role %q, which is not in models.", name, role)
		}
	}
}

// EditWays sets how the roles reach their models. want holds a provider for EveryRole and for each
// role that needs another one.
func EditWays(file, revision string, want map[string]string, changes ...string) (*Draft, error) {
	return tune(file, revision, changes, func(old *Config) (delta, error) {
		d, was := map[string]any{}, old.Ways()
		if want[EveryRole] == "" {
			return nil, errors.New("choose how the models are reached")
		}
		for _, role := range slices.Sorted(maps.Keys(want)) {
			switch name := want[role]; {
			case name == was[role]:
			case role != EveryRole && !roleName.MatchString(role):
				return nil, errors.New("the name of a role has up to 40 letters, digits, - and _")
			case !slices.Contains(old.Choices(), name): // the panel must not name a program to start
				return nil, fmt.Errorf("there is no way %q to reach a model. A program of your own has to stand in factory.yaml, in model_choice.programs", name)
			default:
				d[role] = name
			}
		}
		for role := range was {
			if _, ok := want[role]; !ok {
				d[role] = nil
			}
		}
		return delta{"ways": d}, nil
	})
}

// putWays writes changed ways into the block model_choice of the file.
func putWays(top *yaml.Node, old *Config, d map[string]any) {
	if len(d) == 0 {
		return
	}
	block := section(section(top, "features"), "model_choice")
	if child(block, "on") == nil {
		put(block, "on", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	if name, ok := d[EveryRole].(string); ok {
		put(block, "provider", text(name))
	}
	own := section(block, "roles")
	for _, role := range slices.Sorted(maps.Keys(d)) {
		if role == EveryRole {
			continue
		}
		name, _ := d[role].(string)
		put(own, role, text(name))
	}
	if len(own.Content) == 0 {
		put(block, "roles", nil)
	}
	if kept := remembered(old, d); len(kept) > 0 {
		put(block, "programs", list(kept))
	}
}

// layWays puts changed ways over the settings of the file. A program must stand in the file already.
func layWays(top map[string]any, d map[string]any) error {
	features, _ := top["features"].(map[string]any)
	block, _ := features["model_choice"].(map[string]any)
	f := Feature{On: true, Settings: block}
	if block != nil {
		f.On, _ = block["on"].(bool)
	}
	old := &Config{Features: map[string]Feature{"model_choice": f}}
	features, block = maps.Clone(features), maps.Clone(block)
	if features == nil {
		features = map[string]any{}
	}
	if block == nil {
		block = map[string]any{"on": true}
	}
	own, _ := block["roles"].(map[string]any)
	if own = maps.Clone(own); own == nil {
		own = map[string]any{}
	}
	for role, v := range d {
		name, ok := v.(string)
		switch {
		case v == nil && role != EveryRole:
			delete(own, role)
		case !ok:
			return fmt.Errorf("the way of %s must be the name of a provider", role)
		case strings.HasPrefix(name, "exec:") && !slices.Contains(old.Choices(), name):
			return fmt.Errorf("the program %q does not stand in factory.yaml, so it does not start", name)
		case role == EveryRole:
			block["provider"] = name
		default:
			own[role] = name
		}
	}
	if block["roles"] = own; len(own) == 0 {
		delete(block, "roles")
	}
	if kept := remembered(old, d); len(kept) > 0 {
		all := []any{}
		for _, name := range kept {
			all = append(all, name)
		}
		block["programs"] = all
	}
	features["model_choice"], top["features"] = block, features
	return nil
}

// remembered keeps programs in the list of choices that no role uses after the change.
func remembered(old *Config, d map[string]any) []string {
	out := listed(old.Feature("model_choice").Settings["programs"])
	for role, name := range old.Ways() {
		if now, changed := d[role]; changed && now != name && strings.HasPrefix(name, "exec:") && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// besidesWays are the features without what EditWays may change.
func besidesWays(c *Config) map[string]Feature {
	out := map[string]Feature{} // also for a file without features
	maps.Copy(out, c.Features)
	f, ok := out["model_choice"]
	if !ok {
		return out
	}
	f.Settings = maps.Clone(f.Settings)
	for _, key := range []string{"provider", "roles", "programs"} {
		delete(f.Settings, key)
	}
	if out["model_choice"] = f; f.On && len(f.Settings) == 1 { // the same as without the block
		delete(out, "model_choice")
	}
	return out
}

// WithWays returns the features of c with the ways of from, for a run that is under way.
func (c *Config) WithWays(from *Config) map[string]Feature {
	out := maps.Clone(c.Features)
	if maps.Equal(c.Ways(), from.Ways()) {
		return out
	}
	f, ok := out["model_choice"]
	if !ok {
		f = Feature{On: true, Settings: map[string]any{"on": true}}
	}
	f.Settings = maps.Clone(f.Settings)
	theirs := from.Feature("model_choice").Settings
	for _, key := range []string{"provider", "roles", "programs"} {
		if delete(f.Settings, key); theirs[key] != nil {
			f.Settings[key] = theirs[key]
		}
	}
	if out == nil {
		out = map[string]Feature{}
	}
	out["model_choice"] = f
	return out
}
