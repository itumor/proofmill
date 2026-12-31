package config

import (
	"cmp"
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
	// Who names the classes that a second review decides. No other value is in it: what is not here waits for a person.
	Who map[string]string `json:"who_decides,omitempty"`
}

// Automation returns the switches of r as they stand, also when auto mode covers them.
func (r Route) Automation() Automation {
	a := Automation{Recover: r.Recover, Conflicts: r.ResolveConflicts, Repair: r.RepairMain, Close: r.CloseTicket == nil || *r.CloseTicket, Auto: r.AutoMode, Mode: r.Mode, Who: r.who()}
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
	if slices.ContainsFunc(r.SecondClasses(), func(class string) bool { return r.Asks(class) && !o.Asks(class) }) {
		return true
	}
	kinds := []string{"default"}
	for _, a := range []any{r.Autonomy, o.Autonomy} {
		m, _ := a.(map[string]any)
		kinds = slices.AppendSeq(kinds, maps.Keys(m))
	}
	far := map[string]int{"auto": 1, "auto_now": 2}
	return slices.ContainsFunc(kinds, func(k string) bool { return far[r.Level(k, nil)] > far[o.Level(k, nil)] })
}

// switches are the settings of a route behind Automation, in the order in which they are written.
var switches = []string{"recover", "resolve_conflicts", "repair_main", "autonomy", "close_ticket", "auto_mode", "mode", "who_decides"}

// Switched returns r with the switches of o.
func (r Route) Switched(o Route) Route {
	r.Recover, r.ResolveConflicts, r.RepairMain = o.Recover, o.ResolveConflicts, o.RepairMain
	r.Autonomy, r.CloseTicket, r.AutoMode = o.Autonomy, o.CloseTicket, o.AutoMode
	r.Mode, r.Dark, r.WhoDecides = o.Mode, o.Dark, o.WhoDecides
	return r
}

// SameSwitches reports whether r and o do the same without a person. Auto mode and the dark cover every other
// switch, so that only the number of tries and who decides can still make a difference.
func (r Route) SameSwitches(o Route) bool {
	if r.Dark != o.Dark || r.Mode != o.Mode {
		return false
	}
	if r.Alone() && o.Alone() {
		return equal(Route{Recover: r.Recover, WhoDecides: r.who()}, Route{Recover: o.Recover, WhoDecides: o.who()})
	}
	r.WhoDecides, o.WhoDecides = r.who(), o.who()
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
	r.AutoMode, r.Dark, r.WhoDecides = false, false, nil // the mode stays, and with it the protections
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
	out := map[string]any{"recover": nil, "resolve_conflicts": nil, "repair_main": nil, "close_ticket": nil, "auto_mode": nil, "mode": nil, "who_decides": nil}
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
	if len(a.Who) > 0 {
		out["who_decides"] = a.Who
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
	for _, class := range slices.Sorted(maps.Keys(a.Who)) {
		if why := PersonOnly(class); why != "" {
			return fmt.Errorf("only a person decides about %s, because %s", class, why)
		}
		if a.Who[class] != SecondReview {
			return fmt.Errorf("a person or a second review decides about %s, and nobody else", class)
		}
		if old.Who[class] == "" && !Can["auto_now"] {
			return errors.New("this version cannot ask for a second review yet")
		}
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
				if name == "who_decides" && maps.Equal(whoOf(plain[name]), a.Who) {
					continue // the file may name a person where nobody has to
				}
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
				if !there || name == "who_decides" && maps.Equal(old.Routes[i].who(), a.Who) {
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

// Who decides about a change of a class that always waits for a person.
const (
	Person       = "person"
	SecondReview = "second_review"
	Unclassified = "unclassified" // the class of a change that the factory cannot place
)

// personOnly holds the classes that a second review never decides, each with the reason.
var personOnly = map[string]string{
	"factory_policy": "a factory that may change its own rules has none",
	"secrets":        "a secret that reached the main branch cannot be taken back",
}

// PersonOnly says why a person always decides about a class, or "" when a second review can be chosen for it.
func PersonOnly(class string) string { return personOnly[class] }

// Decides returns who decides about a change of this class: Person or SecondReview. In doubt it is a person,
// also when somebody made r without Load.
func (r Route) Decides(class string) string {
	if r.WhoDecides[class] == SecondReview && class != "" && PersonOnly(class) == "" {
		return SecondReview
	}
	return Person
}

// SecondClasses returns the classes of r that a second review decides, sorted.
func (r Route) SecondClasses() []string {
	var out []string
	for _, class := range slices.Sorted(maps.Keys(r.WhoDecides)) {
		if r.Decides(class) == SecondReview {
			out = append(out, class)
		}
	}
	return out
}

// Asks reports whether r merges a change of this class at once when a second review agrees. The choice alone
// merges nothing: the project has to merge such a change at once if the class were an ordinary one.
func (r Route) Asks(class string) bool {
	return r.Decides(class) == SecondReview && r.Level(class, nil) == "auto_now"
}

// Guarded returns every class that waits for a person when nobody chose anything else.
func (c *Config) Guarded() []string {
	out := []string{Unclassified}
	for _, class := range c.Protected() {
		if !slices.Contains(out, class) {
			out = append(out, class)
		}
	}
	return out
}

// deciders refuses a choice that nobody may make before the schema does, because the message of the schema does
// not say why.
func deciders(doc any) error {
	top, _ := doc.(map[string]any)
	routes, _ := top["routes"].([]any)
	for i, route := range routes {
		r, _ := route.(map[string]any)
		who, _ := r["who_decides"].(map[string]any)
		for _, class := range slices.Sorted(maps.Keys(who)) {
			if why := PersonOnly(class); why != "" && who[class] != Person {
				return fmt.Errorf("factory.yaml: who_decides of route %d: only a person decides about %s, because %s", i+1, class, why)
			}
			if who[class] != Person && who[class] != SecondReview {
				return fmt.Errorf("factory.yaml: who_decides of route %d: %s must be %s or %s", i+1, class, Person, SecondReview)
			}
		}
	}
	return nil
}

func (c *Config) deciderProblems(n int, r Route, add func(format string, a ...any)) {
	for _, class := range slices.Sorted(maps.Keys(r.WhoDecides)) {
		if !slices.Contains(c.Guarded(), class) {
			add("Route %d says who decides about %q, which is neither a protected class nor %s.", n, class, Unclassified)
		}
	}
	if len(r.SecondClasses()) > 0 && c.AllowAutoMode != nil && !*c.AllowAutoMode {
		add("Route %d lets a second review decide, but allow_auto_mode is false.", n)
	}
}

// secondRole is the role in models that the second review uses when it is there.
const secondRole = "second_reviewer"

// SecondReviewer returns the role in models that gives the second review: second_reviewer, or without that one
// the role of the usual review.
func (c *Config) SecondReviewer() string {
	if _, set := c.Models[secondRole]; set || c.Ways()[secondRole] != "" {
		return secondRole
	}
	role, _ := c.Feature("review_agent").Settings["model"].(string)
	return cmp.Or(role, "reviewer")
}

// secondProblems names each model that the second review shares with somebody who writes.
func (c *Config) secondProblems(add func(format string, a ...any)) {
	if !slices.ContainsFunc(c.Routes, func(r Route) bool { return len(r.SecondClasses()) > 0 }) {
		return
	}
	role := c.SecondReviewer()
	for _, writer := range c.writers() { // the same model behind another provider is the same model
		for _, name := range c.Chain(role) {
			if slices.Contains(c.Chain(writer), name) {
				add("The second review uses the role %q, which shares the model %s/%s with the writer %q, and no model may decide about its own work.", role, c.Models[role].Provider, name, writer)
			}
		}
	}
}

// Writers returns the name of every model that may write a change, the further ones too.
func (c *Config) Writers() []string {
	var out []string
	for _, role := range c.writers() {
		out = append(out, c.Chain(role)...)
	}
	return out
}

// whoOf returns the classes that a block who_decides of a file gives to a second review.
func whoOf(block any) map[string]string {
	m, _ := block.(map[string]any)
	return (Route{WhoDecides: texts(m)}).who()
}

func texts(m map[string]any) map[string]string {
	out := map[string]string{}
	for name, v := range m {
		out[name], _ = v.(string)
	}
	return out
}

// who is WhoDecides without the entries that say what is so anyway, and nil when none is left.
func (r Route) who() map[string]string {
	var out map[string]string
	for _, class := range r.SecondClasses() {
		if out == nil {
			out = map[string]string{}
		}
		out[class] = SecondReview
	}
	return out
}
