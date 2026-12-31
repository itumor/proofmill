package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"
)

// Automation is what a project does without a person. People change it on one page of the panel.
type Automation struct {
	Recover   *int   `json:"recover"` // nil: the number for all projects, limits.repair_rounds
	Conflicts bool   `json:"resolve_conflicts"`
	Repair    bool   `json:"repair_main"`
	Merge     string `json:"merge"` // propose, auto or auto_now; "" leaves what the file says
	Close     bool   `json:"close_ticket"`
	Auto      bool   `json:"auto_mode"`      // everything above, without a change of it
	Mode      string `json:"mode,omitempty"` // dark, or "" for a project that follows the switches above
}

// Automation returns the switches of r as they stand, also when auto mode covers them.
func (r Route) Automation() Automation {
	a := Automation{Recover: r.Recover, Conflicts: r.ResolveConflicts, Repair: r.RepairMain, Close: r.CloseTicket == nil || *r.CloseTicket, Auto: r.AutoMode, Mode: r.Mode}
	switch l := r.Autonomy.(type) {
	case nil:
		a.Merge = "propose"
	case string:
		if l == "propose" || l == "auto" || l == "auto_now" {
			a.Merge = l
		}
	}
	return a
}

// asksAtOnce reports whether the settings ask for a merge without earning it first, for some class.
func (r Route) asksAtOnce() bool { return r.WantsDark() || r.atOnce() }

// atOnce reports whether a change of some class merges without earning it first.
func (r Route) atOnce() bool {
	if r.WantsDark() {
		return r.Dark
	}
	if m, ok := r.Autonomy.(map[string]any); ok && slices.Contains(slices.Collect(maps.Values(m)), any("auto_now")) {
		return true
	}
	return r.AutoMode || r.Autonomy == "auto_now"
}

// MayMerge says how far r lets a machine merge: 0 never, 1 after it has earned trust, 2 at once.
func (r Route) MayMerge() int {
	m, _ := r.Autonomy.(map[string]any)
	switch {
	case r.atOnce():
		return 2
	case r.WantsDark():
		return 0
	case r.Autonomy == "auto" || slices.Contains(slices.Collect(maps.Values(m)), any("auto")):
		return 1
	}
	return 0
}

// MergesMore reports whether r lets a machine merge some kind of change that o leaves to a person, or
// merge it without the trust that o asks for. For r it counts what the settings ask for, because an admin can
// turn the dark on; for o it counts what it does now.
func (r Route) MergesMore(o Route) bool {
	r.Dark = r.WantsDark()
	kinds := []string{"default"}
	for _, a := range []any{r.Autonomy, o.Autonomy} {
		m, _ := a.(map[string]any)
		kinds = slices.AppendSeq(kinds, maps.Keys(m))
	}
	far := map[string]int{"auto": 1, "auto_now": 2}
	return slices.ContainsFunc(kinds, func(k string) bool { return far[r.Level(k, nil)] > far[o.Level(k, nil)] })
}

// switches are the settings of a route behind Automation, in the order in which they are written.
var switches = []string{"recover", "resolve_conflicts", "repair_main", "autonomy", "close_ticket", "auto_mode", "mode"}

// Switched returns r with the switches of o.
func (r Route) Switched(o Route) Route {
	r.Recover, r.ResolveConflicts, r.RepairMain = o.Recover, o.ResolveConflicts, o.RepairMain
	r.Autonomy, r.CloseTicket, r.AutoMode = o.Autonomy, o.CloseTicket, o.AutoMode
	r.Mode, r.Dark = o.Mode, o.Dark
	return r
}

// SameSwitches reports whether r and o do the same without a person. Auto mode and the dark cover every other
// switch, so that only the number of tries can still make a difference.
func (r Route) SameSwitches(o Route) bool {
	if r.Dark != o.Dark || r.Mode != o.Mode {
		return false
	}
	if r.Alone() && o.Alone() {
		return equal(Route{Recover: r.Recover}, Route{Recover: o.Recover})
	}
	return equal(Route{}.Switched(r), Route{}.Switched(o))
}

// attended returns r with every merge left to a person.
func (r Route) attended() Route {
	person := func(level any) any {
		if level == "auto" || level == "auto_now" {
			return "propose"
		}
		return level
	}
	r.AutoMode, r.Dark = false, false // the mode stays, and with it the protections
	if m, ok := r.Autonomy.(map[string]any); ok {
		m = maps.Clone(m)
		for class, level := range m {
			m[class] = person(level)
		}
		r.Autonomy = m
	} else {
		r.Autonomy = person(r.Autonomy)
	}
	return r
}

// Follow returns c with the switches that its projects have in n, and with the classes that n protects as
// well. It is c itself when they are the same. A project that n does not have, for example because its labels
// changed, keeps its switches, but a machine merges nothing of it any more.
func (c *Config) Follow(n *Config) *Config {
	now := map[string]Route{}
	for i, r := range n.Routes {
		now[n.Folder(i)] = r
	}
	next := *c
	next.Routes, next.AllowAutoMode, next.ExtraProtected = slices.Clone(c.Routes), n.AllowAutoMode, slices.Clone(c.ExtraProtected)
	for _, class := range n.ExtraProtected {
		if !slices.Contains(next.ExtraProtected, class) {
			next.ExtraProtected = append(next.ExtraProtected, class)
		}
	}
	same := len(next.ExtraProtected) == len(c.ExtraProtected)
	for i, r := range c.Routes {
		if there, ok := now[c.Folder(i)]; ok {
			next.Routes[i] = r.Switched(there)
		} else {
			next.Routes[i] = r.attended()
		}
		if !next.Routes[i].SameSwitches(r) {
			same = false
		}
	}
	if same {
		return c
	}
	return &next
}

// block is a as the file has it. A switch that stands at its default is nil, and autonomy is missing
// when the file keeps it.
func (a Automation) block() map[string]any {
	out := map[string]any{"recover": nil, "resolve_conflicts": nil, "repair_main": nil, "close_ticket": nil, "auto_mode": nil, "mode": nil}
	if a.Recover != nil {
		out["recover"] = *a.Recover
	}
	if a.Conflicts {
		out["resolve_conflicts"] = true
	}
	if a.Repair {
		out["repair_main"] = true
	}
	if !a.Close {
		out["close_ticket"] = false
	}
	if a.Auto {
		out["auto_mode"] = true
	}
	if a.Mode != "" {
		out["mode"] = a.Mode
	}
	switch a.Merge {
	case "":
	case "propose":
		out["autonomy"] = nil
	default:
		out["autonomy"] = a.Merge
	}
	return out
}

func (a Automation) check(old Automation) error {
	if a.Recover != nil && (*a.Recover < 0 || *a.Recover > MaxRecover) {
		return fmt.Errorf("the number of tries must be a whole number from 0 to %d", MaxRecover)
	}
	switch a.Merge {
	case "propose", "auto", "auto_now":
	case "":
		if old.Merge != "" {
			return errors.New("choose who merges")
		}
	default:
		return errors.New("this is no way to merge")
	}
	// A switch that somebody turned on in the file can always go off here.
	if a.Conflicts && !old.Conflicts && !Can["resolve_conflicts"] {
		return errors.New("this version cannot solve merge conflicts yet")
	}
	if a.Merge == "auto_now" && old.Merge != "auto_now" && !Can["auto_now"] {
		return errors.New("this version cannot merge as soon as everything passes yet")
	}
	if a.Auto && !old.Auto && !(Can["auto_now"] && Can["resolve_conflicts"]) {
		return errors.New("auto mode needs the solving of conflicts and the merge at once, and this version does not have both yet")
	}
	switch a.Mode {
	case "":
	case "dark":
		if old.Mode != "dark" && !(Can["auto_now"] && Can["resolve_conflicts"]) {
			return errors.New("a dark project needs the solving of conflicts and the merge at once, and this version does not have both yet")
		}
	default:
		return errors.New("this is no mode of a project")
	}
	return nil
}

// EditAutomation sets the switches of route i, in factory.yaml or, where nobody can write it, in the
// changes file.
func EditAutomation(file, revision string, i int, a Automation, changes ...string) (*Draft, error) {
	// ours is the place of the route in this file: the routes of a company file stand before it.
	ours := func(old *Config) (int, error) {
		if i < 0 || i >= len(old.Routes) {
			return 0, errors.New("the file has no such project")
		}
		if old.FromBase(i) {
			return 0, ErrBase
		}
		return i - old.based, a.check(old.Routes[i].Automation())
	}
	var d *Draft
	var err error
	if len(changes) > 0 && (exists(changes[0]) || !writable(file)) {
		d, err = change(file, revision, changes[0], func(old *Config, top map[string]any) (delta, error) {
			n, err := ours(old)
			if err != nil {
				return nil, err
			}
			routes, _ := top["routes"].([]any)
			names, err := folders(routes)
			if err != nil {
				return nil, err
			}
			plain, _ := routes[n].(map[string]any)
			block := map[string]any{}
			for name, v := range a.block() {
				if was, there := plain[name]; there != (v != nil) || there && !equal(was, v) {
					block[name] = v
				}
			}
			if len(block) == 0 {
				return map[string]map[string]any{"automation": {names[n]: nil}}, nil
			}
			return delta{"automation": {names[n]: block}}, nil
		})
	} else {
		d, err = draft(file, revision, changes, func(top *yaml.Node, old *Config) error {
			n, err := ours(old)
			if err != nil {
				return err
			}
			routes := child(top, "routes")
			if routes == nil || routes.Kind != yaml.SequenceNode || n >= len(routes.Content) {
				return errByHand
			}
			block := a.block()
			for _, name := range switches {
				v, there := block[name]
				if !there {
					continue
				}
				var node *yaml.Node
				if v != nil {
					node = &yaml.Node{}
					if err := node.Encode(v); err != nil {
						return err
					}
				}
				put(routes.Content[n], name, node)
			}
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	// Whatever YAML can do, such as an anchor that two places share, nothing else may change.
	was, is := slices.Clone(d.Old.Routes), slices.Clone(d.New.Routes)
	if len(is) != len(was) || !equal(is[i].Automation(), a) || a.Merge == "" && !equal(is[i].Autonomy, was[i].Autonomy) {
		return nil, errByHand
	}
	is[i] = is[i].Switched(was[i])
	if !equal(was, is) || !equal(d.Old.Connections, d.New.Connections) || !d.rest() {
		return nil, errByHand
	}
	return d, nil
}

// folders names each route of a file as Folder does.
func folders(routes []any) ([]string, error) {
	c, out := &Config{}, []string{}
	for range routes {
		c.Routes = append(c.Routes, Route{})
	}
	for i, r := range routes {
		m, _ := r.(map[string]any)
		b, err := json.Marshal(map[string]any{"from": m["from"], "to": m["to"]})
		if err = errors.Join(err, json.Unmarshal(b, &c.Routes[i])); err != nil {
			return nil, fmt.Errorf("route %d: %w", i+1, err)
		}
	}
	for i := range routes {
		out = append(out, c.Folder(i))
	}
	return out, nil
}
