package web

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// changes is the file with the models, ways and limits that the panel keeps where factory.yaml is read-only.
func (s *server) changes() string { return config.ChangesFile(s.env.Data) }

const (
	fromWhen = "A run that is under way works with this from its next job on. A job that has started keeps what it began with."
	apart    = "The panel cannot write factory.yaml here, so it keeps this in the data folder. It wins over factory.yaml until you go back to the file on the setup page."
)

// number is a limit in words: people read no limit, and no sign for infinity.
func number(v float64) string {
	if math.IsInf(v, 1) {
		return "no limit"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// burden says what every job at the same time costs this machine.
func burden(c *config.Config) string {
	cpus, mb := c.Peak()
	return fmt.Sprintf("One job needs up to %s CPUs and %s MB at its peak, for its worker or for two checks side by side with %s CPUs and %s MB each. This machine or cluster has to carry that for every job at the same time.",
		number(cpus), number(mb), number(c.Limit("check_cpus")), number(c.Limit("check_memory_mb")))
}

// hints says below a field what the limit does.
func hints(c *config.Config) map[string]string {
	return map[string]string{
		"parallel":             burden(c),
		"open_requests":        "Above it a job waits until a person merges one.",
		"repair_rounds":        "How often a job may try again after a failure, in every project without a number of its own. There is always a limit, because a change that can never pass would go round for ever.",
		"usd_per_run":          "A job over it is stopped.",
		"usd_per_day":          "For all jobs of a day together.",
		"usd_per_project_day":  "For all jobs of one project on one day (UTC). The same amount holds for every project. A project that reaches it starts no new job until 00:00 UTC, and the others go on.",
		"worker_cpus":          "For the planner, the writer and the reviewer, each in its own container.",
		"worker_memory_mb":     "A writer that compiles a big repo needs more than the default. Without enough memory the system kills it.",
		"worker_minutes":       "After them the worker is stopped.",
		"worker_quiet_minutes": "A worker that prints nothing for so long is stopped as stalled. 0 is off. Only the docker and kubernetes sandboxes do this. Look at one real run first: the harness has to print its steps to stderr.",
		"check_cpus":           "For one check. Two of them can run side by side.",
		"check_memory_mb":      "For one check.",
		"check_minutes":        "After them the check is stopped, and counts as failed.",
		"transcript_days":      "What Claude Code did for each job, to look at later. 0 keeps none and removes those that are there.",
	}
}

// settingName is limits.parallel or models.writer in the words of the pages.
func settingName(key string) string {
	kind, name, _ := strings.Cut(key, ".")
	if kind == "models" {
		return "model of the " + name
	}
	if kind == "ways" && name == config.EveryRole {
		return "how models are reached"
	} else if kind == "ways" {
		return "how the " + name + " reaches its model"
	}
	for _, r := range config.Ranges {
		if r.Name == name {
			return r.Text
		}
	}
	return name
}

func (s *server) limitsForm(v *visit) {
	c, rev, ok := s.open(v)
	if !ok {
		return
	}
	typed := map[string]string{}
	for _, r := range config.Ranges {
		if x, own := c.Own(r.Name); own && math.IsInf(x, 1) {
			typed["none_"+r.Name] = "on"
		} else if own {
			typed[r.Name] = number(x)
		}
	}
	s.limits(v, http.StatusOK, c, rev, typed, "")
}

func (s *server) limits(v *visit, status int, c *config.Config, rev string, typed map[string]string, wrong string) {
	type row struct {
		config.Range
		Value, Default, Hint string
		Free                 bool
	}
	var rows []row
	hint := hints(c)
	for _, r := range config.Ranges {
		rows = append(rows, row{r, typed[r.Name], number(c.Default(r.Name)), hint[r.Name], typed["none_"+r.Name] != ""})
	}
	s.form(v, status, "limits", "Change the limits", map[string]any{"Revision": rev, "Rows": rows, "Wrong": wrong, "When": fromWhen, "Guess": estimates(c)})
}

func (s *server) limitsChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	rev, step := v.r.PostFormValue("revision"), v.r.PostFormValue("step")
	typed, want, err := map[string]string{}, map[string]float64{}, error(nil)
	for _, r := range config.Ranges {
		typed[r.Name] = field(v, r.Name)
		if r.None && field(v, "none_"+r.Name) != "" { // it wins over a number that still stands in the field
			typed["none_"+r.Name], want[r.Name] = "on", math.Inf(1)
			continue
		} else if typed[r.Name] == "" {
			continue // the default
		}
		x, bad := strconv.ParseFloat(typed[r.Name], 64)
		if (bad != nil || math.IsInf(x, 0)) && err == nil {
			err = r.Wrong()
		}
		want[r.Name] = x
	}
	if step == "back" {
		s.limits(v, http.StatusOK, c, rev, typed, "")
		return
	}
	var d *config.Draft
	if err == nil {
		d, err = config.EditLimits(s.current().File, rev, want, s.changes())
	}
	if errors.Is(err, config.ErrChanged) {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	} else if err != nil {
		s.limits(v, http.StatusUnprocessableEntity, c, rev, typed, sentence(err))
		return
	}
	s.review(v, d, "Save the limits", "/setup/limits", loosened(d))
}

// loosened warns of each limit that is gone after the change.
func loosened(d *config.Draft) (notes []string) {
	open := func(name string) bool { return math.IsInf(d.New.Limit(name), 1) && !math.IsInf(d.Old.Limit(name), 1) }
	run, day, project := open("usd_per_run"), open("usd_per_day"), open("usd_per_project_day")
	neither := math.IsInf(d.New.Limit("usd_per_run"), 1) && math.IsInf(d.New.Limit("usd_per_day"), 1)
	switch {
	case (run || day) && neither && !math.IsInf(d.New.Limit("usd_per_project_day"), 1):
		notes = append(notes, "Only the amount of each project for a day stops the cost now.")
	case (run || day || project) && neither:
		notes = append(notes, "Without both amounts nothing in the factory stops the cost. Set a limit at the provider of the model.")
	case run:
		notes = append(notes, "No amount stops a single job any more. One that goes wrong can use up the whole amount of the day.")
	case day:
		notes = append(notes, "No amount stops the factory for the day any more. Only each job has its limit.")
	}
	if project && !neither {
		notes = append(notes, "No project has an amount of its own any more, so one project can use up the money of all.")
	}
	if open("open_requests") {
		notes = append(notes, "The factory opens requests also when nobody merges them.")
	}
	if open("parallel") {
		notes = append(notes, "Every waiting job starts at once. "+burden(d.New))
	}
	return notes
}

// roles lists who has a model or may have one: the usual three, those that a feature names, and the rest.
func roles(c *config.Config) []string {
	out := []string{"planner", "writer", "reviewer"}
	for _, port := range []string{"plan", "review_agent"} {
		if role, _ := c.Feature(port).Settings["model"].(string); role != "" {
			out = append(out, role)
		}
	}
	out = append(out, slices.Sorted(maps.Keys(c.Models))...)
	out = append(out, slices.Sorted(maps.Keys(c.Ways()))...)
	seen := map[string]bool{config.EveryRole: true}
	return slices.DeleteFunc(out, func(r string) bool { was := seen[r]; seen[r] = true; return was })
}

var spoken = map[string]string{"claude-code": "Claude Code", "codex": "Codex", "opencode": "OpenCode", "anthropic": "Anthropic", "bedrock": "Amazon Bedrock",
	"vertex": "Google Vertex AI", "openai": "OpenAI", "openai-compatible": "a server that speaks like OpenAI"}

// described is the harness and the provider of a model in words.
func described(m config.Model) string {
	if m.Harness == "" {
		return ""
	}
	return cmp.Or(spoken[m.Harness], m.Harness) + " with " + cmp.Or(spoken[m.Provider], m.Provider)
}

// thinking is the effort of role in words, or empty for a role without a model.
func thinking(c *config.Config, role string) string {
	if _, ok := c.Models[role]; !ok {
		return ""
	}
	return cmp.Or(c.Efforts[role], "default of the model")
}

// level is one choice in the list "Thinking".
type level struct {
	Value, Text string
	On          bool
}

// efforts lists the levels that role can have. The harness is a choice of the same form, so without levels of
// the way these are those of every harness, and a level that not all of them have says whose it is. A level that
// the provider does not report for the chosen model is left out.
func efforts(c *config.Config, role, now string, chosen ports.Offer) (out []level) {
	names := ports.WayOf(ports.Env{Config: c}, c.Way(role)).Efforts
	have, all := map[string][]string{}, 0
	if len(names) == 0 {
		seen := ""
		for _, p := range config.Pairs() { // sorted by harness
			list := config.Levels(p[0])
			if p[0] == seen || len(list) == 0 {
				continue
			}
			seen, all = p[0], all+1
			for _, name := range list {
				if have[name] == nil {
					names = append(names, name)
				}
				have[name] = append(have[name], cmp.Or(spoken[p[0]], p[0]))
			}
		}
	}
	names = chosen.Levels(names)
	if now != "" && !slices.Contains(names, now) {
		names = append(names, now) // a choice that is wrong must not go away without a word
	}
	for _, name := range names {
		x := level{name, name, name == now}
		if n := len(have[name]); n > 0 && n < all {
			x.Text += ", only with " + strings.Join(have[name], " and ")
		}
		out = append(out, x)
	}
	return out
}

func (s *server) modelsForm(v *visit) {
	if c, rev, ok := s.open(v); ok {
		s.models(v, http.StatusOK, c, rev, roles(c), c.Models, c.Efforts, "", false)
	}
}

// models shows the form. With fresh it asks the providers for their models at once.
func (s *server) models(v *visit, status int, c *config.Config, rev string, names []string, all map[string]config.Model, effort map[string]string, wrong string, fresh bool) {
	type choice struct {
		Value, Text string
		On          bool
	}
	type role struct {
		N         int
		Role, Key string
		Kept      bool // the key is a file or a command
		M         config.Model
		Kinds     []choice
		Efforts   []level
		choices
	}
	var list []role
	groups := s.groups(v, c, names, fresh)
	for n, name := range names {
		m := all[name]
		chosen := choose(c, name, groups[name], m)
		x := role{N: n, Role: name, M: m, choices: chosen, Efforts: efforts(c, name, effort[name], chosen.offer), Key: variable(m.Key), Kept: m.Key != "" && !strings.HasPrefix(m.Key, "env:")}
		if x.Kept {
			x.Key = ""
		}
		pairs := config.Pairs()
		if old := c.Models[name]; old.Harness == "stub" {
			pairs = append(pairs, [2]string{old.Harness, old.Provider})
		}
		for _, p := range pairs {
			x.Kinds = append(x.Kinds, choice{p[0] + " " + p[1], described(config.Model{Harness: p[0], Provider: p[1]}), p[0] == m.Harness && p[1] == m.Provider})
		}
		list = append(list, x)
	}
	s.form(v, status, "models", "Change the models", map[string]any{"Revision": rev, "Roles": list, "Wrong": wrong, "When": fromWhen})
}

func (s *server) modelsChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	rev, step := v.r.PostFormValue("revision"), v.r.PostFormValue("step")
	want, effort, names := map[string]config.Model{}, map[string]string{}, []string{}
	filled := map[string]config.Model{} // also what stands beside "No model"
	levels := map[string]string{}
	for n := range 50 {
		i := strconv.Itoa(n)
		role := field(v, "role"+i)
		if role == "" {
			break
		}
		names = append(names, role)
		m := config.Model{Model: modelName(v, i), URL: field(v, "url"+i)}
		var chosen bool
		m.Harness, m.Provider, chosen = strings.Cut(field(v, "kind"+i), " ")
		if key := field(v, "key"+i); key != "" {
			m.Key = "env:" + key
		} else if old := c.Models[role].Key; !strings.HasPrefix(old, "env:") {
			m.Key = old // a file or a command that the config names stays
		}
		filled[role], levels[role] = m, field(v, "effort"+i)
		if chosen { // or no model
			want[role], effort[role] = m, levels[role]
		}
	}
	if step == "back" || step == "list" {
		s.models(v, http.StatusOK, c, rev, names, filled, levels, "", step == "list")
		return
	}
	var d *config.Draft
	var err error
	for _, role := range names {
		if key := want[role].Key; key != "" && key == v.policy.Login.ClientSecret {
			err = fmt.Errorf("%s: this variable holds the secret of the login, and it must not go to a model server", role)
		}
	}
	if err == nil {
		d, err = config.EditEfforts(s.current().File, rev, want, effort, s.changes())
	}
	if err == nil {
		for _, role := range slices.Sorted(maps.Keys(d.New.Efforts)) {
			if d.Old.Efforts[role] == d.New.Efforts[role] && d.Old.Models[role] == d.New.Models[role] {
				continue
			}
			if err = ports.CheckEffort(ports.Env{Config: d.New}, role); err != nil {
				break
			}
		}
	}
	if errors.Is(err, config.ErrChanged) {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	} else if err != nil {
		s.models(v, http.StatusUnprocessableEntity, c, rev, names, filled, levels, sentence(err), false)
		return
	}
	var notes []string
	for _, role := range slices.Sorted(maps.Keys(d.New.Models)) {
		was, is := d.Old.Models[role], d.New.Models[role]
		if was == is && d.Old.Efforts[role] == d.New.Efforts[role] {
			continue
		}
		if note := s.unreported(v, c, role, is, d.New.Efforts[role]); note != "" {
			notes = append(notes, note)
		}
		if more := d.New.Further[role]; len(more) > 0 {
			notes = append(notes, fmt.Sprintf("The %s keeps its further models: %s. They go to the same server with the same key, and only factory.yaml changes them.", role, strings.Join(more, ", ")))
		}
		if is.Key != "" && (is.Key != was.Key || is.Home() != was.Home()) {
			notes = append(notes, fmt.Sprintf("The factory will send the key in %s to %s.", variable(is.Key), is.Home()))
		}
		if unset(is.Key) {
			notes = append(notes, fmt.Sprintf("The variable %s is not set for this panel. Set it where the factory runs. A run that is under way without it keeps its old models.", variable(is.Key)))
		} else if err := works(d.New, role); err != nil {
			notes = append(notes, "No job can work with this yet: "+err.Error()+".")
		}
	}
	slices.Sort(notes)
	s.review(v, d, "Save the models", "/setup/models", slices.Compact(notes))
}

// works asks the model choice what a job would ask, without a call to the model server.
func works(c *config.Config, role string) error {
	m, ok, err := ports.One[ports.Models](ports.Env{Config: c, Route: c.Routes[0]}, "model_choice")
	if err != nil || !ok {
		return err
	}
	_, err = m.Worker(role)
	return err
}

// reset goes back to what factory.yaml says.
func (s *server) reset(v *visit) {
	if _, _, ok := s.open(v); !ok {
		return
	}
	if v.r.PostFormValue("step") == "back" {
		http.Redirect(v.w, v.r, "/setup", http.StatusSeeOther)
		return
	}
	d, err := config.DropChanges(s.current().File, v.r.PostFormValue("revision"), s.changes())
	if err != nil {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	}
	var notes []string
	if d.Old == nil {
		notes = []string{"The changes from the panel do not fit factory.yaml any more, so this page cannot list them."}
	}
	s.review(v, d, "Go back to factory.yaml", "/setup/reset", notes)
}

// review shows what a change of models, ways or limits does, and saves it in the second step.
func (s *server) review(v *visit, d *config.Draft, title, action string, notes []string) {
	old := d.Old
	if old == nil {
		old = &config.Config{}
	}
	var rows []diff
	limit := func(c *config.Config, name string) string {
		if _, own := c.Own(name); !own {
			return number(c.Limit(name)) + ", the default"
		}
		return number(c.Limit(name))
	}
	for _, r := range config.Ranges {
		rows = append(rows, diff{r.Text, limit(old, r.Name), limit(d.New, r.Name)})
	}
	rows = append(rows, diff{"How models are reached", wayTitle(old, config.EveryRole), wayTitle(d.New, config.EveryRole)})
	names := roles(old)
	for _, role := range roles(d.New) {
		if !slices.Contains(names, role) {
			names = append(names, role)
		}
	}
	for _, role := range names {
		was, is := old.Models[role], d.New.Models[role]
		title := strings.ToUpper(role[:1]) + role[1:]
		rows = append(rows, diff{title + ", reached", wayTitle(old, role), wayTitle(d.New, role)}, diff{title + ", model", was.Model, is.Model}, diff{title + ", thinking", thinking(old, role), thinking(d.New, role)}, diff{title + ", further models", strings.Join(old.Further[role], ", "), strings.Join(d.New.Further[role], ", ")}, diff{title + ", runs in", described(was), described(is)},
			diff{title + ", server", was.Home(), is.Home()}, diff{title + ", variable with the key", variable(was.Key), variable(is.Key)})
		if was.Home() == is.Home() && was.URL != is.URL {
			rows = append(rows, diff{title + ", address", "another path on this server", cmp.Or(is.URL, "the usual one")})
		}
	}
	var alone []string // projects that merge more after it
	if action == "/setup/reset" {
		for i, r := range d.New.Routes {
			title, is, was, before := routeName(r), r.Automation(), config.Automation{}, config.Route{}
			if i < len(old.Routes) {
				before = old.Routes[i]
				was = before.Automation()
			}
			if r.MergesMore(before) {
				alone = append(alone, title)
			}
			rows = append(rows, diff{title + ", automation", automationWords(was), automationWords(is)})
		}
	}
	rows = differences(rows...)
	if d.Old != nil && len(rows) == 0 && action != "/setup/reset" {
		s.form(v, http.StatusOK, "confirm", title, map[string]any{"Same": true, "Action": action, "Fields": carried(v)})
		return
	}
	saves := v.r.PostFormValue("step") == "save"
	if !saves || len(alone) > 0 && v.r.PostFormValue("sure") != "on" {
		notes = append([]string{fromWhen}, notes...)
		if d.Apart && action != "/setup/reset" {
			notes = append(notes, apart)
		}
		data, status := map[string]any{"Rows": rows, "Notes": notes, "Action": action, "Fields": unsure(v)}, http.StatusOK
		if len(alone) > 0 {
			data["Sure"] = "I know that changes of " + strings.Join(alone, ", ") + " can reach the main branch without a person."
		}
		if saves {
			data["Wrong"], status = tickFirst, http.StatusUnprocessableEntity
		}
		s.form(v, status, "confirm", title, data)
		return
	}
	detail := map[string]any{"settings": strings.TrimPrefix(action, "/setup/"), "is": tuned(d.New)}
	if d.Old != nil {
		detail["was"] = tuned(d.Old)
	}
	s.save(v, d, detail)
}

// tuned is what the log keeps. It names variables and servers, and no command or login.
func tuned(c *config.Config) map[string]any {
	limits, models := config.Limits{}, map[string]any{}
	for _, r := range config.Ranges {
		limits[r.Name] = c.Limit(r.Name)
	}
	for role, m := range c.Models {
		said := map[string]string{"harness": m.Harness, "provider": m.Provider, "model": m.Model, "server": m.Home(), "key": variable(m.Key)}
		if more := c.Further[role]; len(more) > 0 {
			said["further"] = strings.Join(more, ", ")
		}
		if level := c.Efforts[role]; level != "" {
			said["effort"] = level
		}
		models[role] = said
	}
	automation := map[string]config.Automation{}
	for _, r := range c.Routes {
		automation[routeName(r)] = r.Automation()
	}
	return map[string]any{"limits": limits, "models": models, "ways": c.Ways(), "automation": automation}
}

// laid says which settings come from the panel and not from factory.yaml.
func (s *server) laid(c *config.Config) (names []string, there bool) {
	for _, key := range c.Changed() {
		if folder, ok := strings.CutPrefix(key, "automation."); ok {
			for i, r := range c.Routes {
				if c.Folder(i) == folder {
					names = append(names, "automation of "+routeName(r))
				}
			}
			continue
		}
		names = append(names, settingName(key))
	}
	_, err := os.Stat(s.changes())
	return names, err == nil
}
