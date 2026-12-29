package web

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/trace"
)

// guess is how the pages call dollars that nobody sends a bill for.
const guess = "estimate, not billed"

// reached is one way in use, in the words of the setup page.
type reached struct {
	Who, Title, About string
	Estimated         bool
	Missing           []string
}

func ways(c *config.Config) (out []reached) {
	for _, x := range ports.Reach(ports.Env{Config: c}) {
		who := "The " + x.Role
		if x.Role == config.EveryRole {
			who = "Every role"
			if len(c.Ways()) > 1 {
				who = "Every other role"
			}
		}
		out = append(out, reached{who, x.Way.Title, x.Way.About, x.Way.Estimated, slices.Concat(x.Unfit, x.Missing)})
	}
	return out
}

func (s *server) waysForm(v *visit) {
	if c, rev, ok := s.open(v); ok {
		s.ways(v, http.StatusOK, c, rev, roles(c), c.Ways(), "")
	}
}

func (s *server) ways(v *visit, status int, c *config.Config, rev string, names []string, all map[string]string, wrong string) {
	type choice struct {
		Name, Title, About string
		On, Off            bool // Off: this role cannot use it
		Missing            []string
	}
	type role struct {
		N     int
		Role  string
		Ways  []choice
		Usual bool
	}
	env := ports.Env{Config: c}
	known := map[string]ports.Way{}
	var main []choice
	for _, name := range c.Choices() {
		w := ports.WayOf(env, name)
		known[name] = w
		x := choice{Name: name, Title: w.Title, About: w.About, On: all[config.EveryRole] == name}
		if w.Needs != nil {
			env.Name, env.Settings = name, c.Feature("model_choice").Settings
			x.Missing = w.Needs(env)
		}
		main = append(main, x)
	}
	var list []role
	for n, name := range names {
		x := role{N: n, Role: name, Usual: all[name] == ""}
		for _, w := range main {
			x.Ways = append(x.Ways, choice{Name: w.Name, Title: w.Title, On: all[name] == w.Name, Off: known[w.Name].Fits(name) != nil})
		}
		list = append(list, x)
	}
	s.form(v, status, "ways", "Change how models are reached", map[string]any{"Revision": rev, "Main": main, "Roles": list, "Wrong": wrong, "When": fromWhen})
}

func (s *server) waysChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	rev, step := v.r.PostFormValue("revision"), v.r.PostFormValue("step")
	want, names := map[string]string{config.EveryRole: field(v, "way")}, []string{}
	for n := range 50 {
		role := field(v, "role"+strconv.Itoa(n))
		if role == "" {
			break
		}
		names = append(names, role)
		if way := field(v, "way"+strconv.Itoa(n)); way != "" {
			want[role] = way
		}
	}
	if step == "back" {
		s.ways(v, http.StatusOK, c, rev, names, want, "")
		return
	}
	d, err := config.EditWays(s.current().File, rev, want, s.changes())
	var notes []string
	if err == nil {
		notes, err = reachable(d)
	}
	if errors.Is(err, config.ErrChanged) {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	} else if err != nil {
		s.ways(v, http.StatusUnprocessableEntity, c, rev, names, want, sentence(err))
		return
	}
	s.review(v, d, "Save how models are reached", "/setup/ways", notes)
}

// reachable refuses a way that does not fit a role, and says what else has to happen.
func reachable(d *config.Draft) (notes []string, err error) {
	was := map[string]bool{}
	for _, x := range ports.Reach(ports.Env{Config: d.Old}) {
		for _, why := range x.Unfit {
			was[why] = true
		}
	}
	for _, x := range ports.Reach(ports.Env{Config: d.New}) {
		for _, why := range x.Unfit {
			if !was[why] {
				return nil, errors.New(strings.TrimSuffix(why, "."))
			}
		}
		notes = append(notes, x.Missing...)
		if x.Way.Estimated {
			notes = append(notes, fmt.Sprintf("The dollars of %q are an %s. They count for the limits all the same.", x.Way.Title, guess))
		}
	}
	for _, role := range roles(d.New) {
		_, set := d.New.Models[role]
		if d.Old.Way(role) == d.New.Way(role) || !set && role != "writer" && d.New.Way(role) == "builtin" {
			continue
		}
		if err := works(d.New, role); err != nil {
			notes = append(notes, fmt.Sprintf("No job can work with this yet: %v.", err))
		}
	}
	slices.Sort(notes)
	return slices.Compact(notes), nil
}

// wayTitle is how role reaches its model, for the page that compares old and new.
func wayTitle(c *config.Config, role string) string {
	name, own := c.Ways()[role]
	if !own {
		return "like every other role"
	}
	if w := ports.WayOf(ports.Env{Config: c}, name); w.Title != name {
		return w.Title + " (" + name + ")"
	}
	return name
}

// estimates reports whether a way in use gives dollars that nobody bills.
func estimates(c *config.Config) bool {
	return slices.ContainsFunc(ports.Reach(ports.Env{Config: c}), func(x ports.Reached) bool { return x.Way.Estimated })
}

// opening is how a person looks at the work of one role with Claude Code.
type opening struct{ Role, Command, Until string }

func (s *server) openings(job string) (out []opening) {
	days := int(s.config().Limit("transcript_days"))
	for _, t := range trace.Transcripts(s.env.Data, job) {
		line := "proofmill open " + job + " --role " + t.Role
		if data, err := filepath.Abs(s.env.Data); err == nil && s.local { // others need not know the folders of the server
			line = "proofmill --data " + shell(data) + " open " + job + " --role " + t.Role
		}
		out = append(out, opening{t.Role, line, t.At.UTC().AddDate(0, 0, days).Format(time.DateOnly)})
	}
	return out
}

// shell makes s one word for a shell.
func shell(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func clock(t time.Time) string { return t.UTC().Format("15:04:05 UTC") }
