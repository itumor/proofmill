package autonomy

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

// OpenConditions says in one sentence each what still speaks against running route i without people: a
// setting that is missing, or a number of the log below its target. It is empty when nothing does. The
// package that compares the numbers with their targets sets it. A version without one runs nothing dark.
var OpenConditions = func(c *config.Config, i int, recs []audit.Record, now time.Time) []string {
	return []string{"This version cannot tell whether a project is ready to run without people."}
}

// Darkness is what the log says about a project that asks to run without people.
type Darkness struct {
	Project string   `json:"project"` // config.Folder, so that another repo or label asks an admin again
	Name    string   `json:"name,omitempty"`
	Servers []string `json:"servers,omitempty"` // of its two connections, which keep their name when they get another address
	On      bool     `json:"-"`
	Known   bool     `json:"-"` // an admin turned it on at some time
	Why     string   `json:"why"`
	Open    []string `json:"open,omitempty"` // the conditions that ended it
}

const (
	darkOn  = "dark.on"
	darkOff = "dark.off"
)

// allowed says whether d lets route i run without people. A connection that points at another server asks an
// admin again.
func (d Darkness) allowed(c *config.Config, i int) bool {
	return d.On && slices.Equal(d.Servers, servers(c, c.Routes[i]))
}

func servers(c *config.Config, r config.Route) []string {
	return []string{c.Connections[r.From.Connection].Home(), c.Connections[r.To.Connection].Home()}
}

// darkness returns the last word of the log about each project.
func darkness(recs []audit.Record) map[string]Darkness {
	out := map[string]Darkness{}
	for _, r := range recs {
		var d Darkness
		if r.Action != darkOn && r.Action != darkOff || json.Unmarshal(r.Detail, &d) != nil {
			continue
		}
		d.On, d.Known = r.Action == darkOn, true
		out[d.Project] = d
	}
	return out
}

// Darken marks each project of c that runs without people now: its settings ask for it, an admin turned it
// on, nothing has ended that since, and every condition is met at this moment. Every other one keeps a
// person who merges. It writes nothing, so a page or a report may call it.
func Darken(c *config.Config, recs []audit.Record, now time.Time) {
	last := darkness(recs)
	for i, r := range c.Routes {
		c.Routes[i].Dark = r.WantsDark() && last[c.Folder(i)].allowed(c, i) && c.Feature("gates").On && c.Feature("audit").On && len(OpenConditions(c, i, recs, now)) == 0
	}
}

// WhyLight says why route i does not run without people although its settings ask for it, or "". open are
// the conditions that are not met now.
func WhyLight(c *config.Config, i int, recs []audit.Record, now time.Time) (why string, open []string) {
	if !c.Routes[i].WantsDark() {
		return "", nil
	}
	open = OpenConditions(c, i, recs, now)
	switch d := darkness(recs)[c.Folder(i)]; {
	case !d.Known:
		return "no admin has turned it on yet", open
	case !d.On:
		return cmp.Or(d.Why, "it was turned off"), open
	case !d.allowed(c, i):
		return elsewhere, open
	case len(open) > 0:
		return ended(open), open
	case !c.Feature("gates").On || !c.Feature("audit").On:
		return "it needs the features gates and audit", nil
	}
	return "", nil
}

const elsewhere = "a connection of the project has another address now"

func ended(open []string) string {
	return "a condition is not met any more: " + strings.Join(open, " ")
}

// Fall ends the dark for good where a condition is not met any more, or where the settings do not ask for it
// any more. From then on only an admin turns it on again, also when the numbers get better. It returns one
// line for each project.
func Fall(c *config.Config, recs []audit.Record, record Record, now time.Time) (did []string, err error) {
	last := darkness(recs)
	asks := map[string]bool{}
	var errs []error
	off := func(d Darkness) {
		if err := record(darkOff, "", d); err != nil {
			errs = append(errs, err)
			return
		}
		did = append(did, cmp.Or(d.Name, d.Project)+" does not run without people any more: "+d.Why)
	}
	for i, r := range c.Routes {
		id := c.Folder(i)
		if asks[id] = r.WantsDark(); !asks[id] || !last[id].On {
			continue
		}
		if !last[id].allowed(c, i) {
			off(Darkness{Project: id, Name: name(r), Why: elsewhere})
		} else if open := OpenConditions(c, i, recs, now); len(open) > 0 {
			off(Darkness{Project: id, Name: name(r), Why: ended(open), Open: open})
		}
	}
	for id, d := range last {
		if d.On && !asks[id] {
			off(Darkness{Project: id, Name: d.Name, Why: "the settings do not ask for it any more"})
		}
	}
	slices.Sort(did)
	return did, errors.Join(errs...)
}

// GoDark turns the dark on for route i, or names the conditions that are open. Only an admin may ask for it.
func GoDark(c *config.Config, i int, recs []audit.Record, record Record, now time.Time) (open []string, err error) {
	switch {
	case !c.Routes[i].WantsDark():
		return nil, errors.New("the settings of the project do not say mode: dark")
	case !c.Feature("gates").On || !c.Feature("audit").On:
		return nil, errors.New("a dark project needs the features gates and audit")
	case c.AllowAutoMode != nil && !*c.AllowAutoMode:
		return nil, errors.New("allow_auto_mode is false, so no project runs without people")
	}
	if open = OpenConditions(c, i, recs, now); len(open) > 0 {
		return open, nil
	}
	return nil, record(darkOn, "", Darkness{Project: c.Folder(i), Name: name(c.Routes[i]), Servers: servers(c, c.Routes[i]), Why: "an admin turned it on, and every condition is met"})
}

// Early says whether u was open already when an admin turned the dark on for its project. Nobody looked at it
// as one that merges alone, and it can be from a night that ended badly, so a person merges it.
func (s State) Early(c *config.Config, u *Unit) bool {
	for i, r := range c.Routes {
		if r.WantsDark() && RouteID(c, r) == u.Route && u.Seq < s.dark[c.Folder(i)] {
			return true
		}
	}
	return false
}

// name is what the panel and the command results call a project.
func name(r config.Route) string {
	return cmp.Or(r.Name, r.From.Connection+" to "+strings.Join(r.To.Repos, ", "))
}

// Project finds a project by the name that people see.
func Project(c *config.Config, called string) (int, error) {
	var known []string
	found := -1
	for i, r := range c.Routes {
		known = append(known, name(r))
		if !strings.EqualFold(name(r), called) {
			continue
		}
		if found >= 0 {
			return 0, fmt.Errorf("two projects are called %q, so give one of them another name", called)
		}
		found = i
	}
	if found < 0 {
		return 0, fmt.Errorf("there is no project %q, only: %s", called, strings.Join(known, "; "))
	}
	return found, nil
}
