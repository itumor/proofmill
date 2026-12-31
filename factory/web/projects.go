package web

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// variable is the name in a reference to the environment. Other references may name a program or a
// path, so the pages only say what kind they are.
func variable(ref string) string {
	kind, rest, _ := strings.Cut(ref, ":")
	switch kind {
	case "env":
		return rest
	case "file":
		return "a file"
	case "exec":
		return "a command"
	}
	return ""
}

// unset reports whether the panel, and so each run that it starts, lacks the variable.
func unset(ref string) bool {
	name, ok := strings.CutPrefix(ref, "env:")
	return ok && os.Getenv(name) == ""
}

// mayChange reports whether this page shows ways to change the settings.
func (s *server) mayChange(v *visit) bool {
	e := s.current()
	return e.File != "" && e.Load != nil && v.may(ports.AuthRequest{Action: "configure"}).Allow
}

// diff is one difference that the person confirms.
type diff struct{ What, Old, New string }

func differences(rows ...diff) []diff {
	return slices.DeleteFunc(rows, func(r diff) bool { return r.Old == r.New })
}

func words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func field(v *visit, name string) string { return strings.TrimSpace(v.r.PostFormValue(name)) }

// open finds what a form is about and refuses those who may not change it.
func (s *server) open(v *visit) (*config.Config, string, bool) {
	if !s.mayChange(v) {
		s.say(v.w, http.StatusForbidden, "Not allowed: only an admin changes the setup.")
		return nil, "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.env.Config, s.revision, true
}

// form shows a page on which nothing moves by itself.
func (s *server) form(v *visit, status int, page, title string, data map[string]any) {
	data["Off"] = true
	if status != http.StatusOK {
		v.w.Header().Set("Content-Type", "text/html; charset=utf-8")
		v.w.WriteHeader(status)
	}
	s.show(v, page, title, data)
}

func (s *server) projectForm(v *visit) {
	c, rev, ok := s.open(v)
	if !ok {
		return
	}
	n, p := -1, config.Project{Level: "propose"}
	if x := v.r.FormValue("n"); x != "" {
		var err error
		if n, err = strconv.Atoi(x); err != nil || n < 0 || n >= len(c.Routes) {
			s.say(v.w, http.StatusNotFound, "There is no such project.")
			return
		}
		if c.FromBase(n) {
			s.say(v.w, http.StatusConflict, sentence(config.ErrBase))
			return
		}
		p = c.Routes[n].Project()
	}
	s.project(v, http.StatusOK, c, rev, n, p, recovery(p), "")
}

// recovery is the number of tries as the form shows it. Empty means the default of the factory.
func recovery(p config.Project) string {
	if p.Recover == nil {
		return ""
	}
	return strconv.Itoa(*p.Recover)
}

// project shows the form. tries is the text of its field, which may be no number yet.
func (s *server) project(v *visit, status int, c *config.Config, rev string, n int, p config.Project, tries, wrong string) {
	type choice struct {
		Name, Text string
		On         bool
	}
	var from, to, packages []choice
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		conn := c.Connections[name]
		text := name + ": " + conn.Type
		if h := conn.Home(); h != "" {
			text += " at " + h
		}
		if slices.Contains(config.Trackers, conn.Type) {
			from = append(from, choice{name, text, name == p.From})
		}
		if slices.Contains(config.Forges, conn.Type) {
			to = append(to, choice{name, text, name == p.To})
		}
	}
	known := packs.Builtin()
	for _, name := range p.Packs { // a folder of the company
		if !slices.Contains(known, name) {
			known = append(known, name)
		}
	}
	for _, name := range known {
		packages = append(packages, choice{name, name, slices.Contains(p.Packs, name)})
	}
	title := "Add a project"
	if n >= 0 {
		title = "Change " + routeName(c.Routes[n])
	}
	s.form(v, status, "project", title, map[string]any{"N": n, "Revision": rev, "Extends": s.config().Extends(), "P": p, "From": from, "To": to, "Packs": packages, "Wrong": wrong,
		"Labels": strings.Join(p.Labels, ", "), "Repos": strings.Join(p.Repos, "\n"),
		"Recover": tries, "MaxRecover": config.MaxRecover, "Default": number(c.Limit("repair_rounds"))})
}

func (s *server) projectChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	n, err := strconv.Atoi(v.r.PostFormValue("n"))
	if err != nil || n < -1 {
		s.say(v.w, http.StatusBadRequest, "There is no such project.")
		return
	}
	rev, step := v.r.PostFormValue("revision"), v.r.PostFormValue("step")
	p := &config.Project{Name: field(v, "name"), From: field(v, "from"), Path: field(v, "path"), Labels: words(v.r.PostFormValue("labels")), Query: field(v, "query"),
		To: field(v, "to"), Repos: words(v.r.PostFormValue("repos")), Packs: v.r.PostForm["pack"], Level: field(v, "level")}
	tries, noNumber := field(v, "recover"), error(nil)
	if tries != "" {
		if x, err := strconv.Atoi(tries); err != nil {
			noNumber = config.ErrRecover
		} else {
			p.Recover = &x
		}
	}
	if step == "back" {
		s.project(v, http.StatusOK, c, rev, min(n, len(c.Routes)-1), *p, tries, "")
		return
	}
	gone := step == "remove" || step == "remove now"
	if gone {
		p, noNumber = nil, nil
	}
	var d *config.Draft
	if err = noNumber; err == nil {
		d, err = config.EditProject(s.current().File, rev, n, p, s.changes())
	}
	if err != nil {
		if errors.Is(err, config.ErrChanged) || errors.Is(err, config.ErrBase) || gone {
			s.say(v.w, http.StatusConflict, sentence(err))
			return
		}
		s.project(v, http.StatusUnprocessableEntity, c, rev, min(n, len(c.Routes)-1), *p, tries, sentence(err))
		return
	}
	var was, is config.Project
	if n >= 0 {
		was = d.Old.Routes[n].Project()
	}
	if p != nil {
		is = *p
	}
	name := cmp.Or(is.Name, was.Name)
	if name == "" {
		name = routeName(d.Old.Routes[n])
	}
	level := func(l string, there bool) string {
		if there && l == "" {
			return "as in the file"
		}
		return l
	}
	rows := differences(diff{"Name", was.Name, is.Name}, diff{"Tasks come from", was.From, is.From}, diff{"Place of the tasks", was.Path, is.Path},
		diff{"Labels a task needs", strings.Join(was.Labels, ", "), strings.Join(is.Labels, ", ")}, diff{"Filter", was.Query, is.Query},
		diff{"Code goes to", was.To, is.To}, diff{"Repos", strings.Join(was.Repos, ", "), strings.Join(is.Repos, ", ")},
		diff{"Checks for", strings.Join(was.Packs, ", "), strings.Join(is.Packs, ", ")}, diff{"Try again after a failure", recovery(was), recovery(is)}, diff{"Level", level(was.Level, n >= 0), level(is.Level, p != nil)})
	if step != "save" && step != "remove now" {
		var notes []string
		if p != nil {
			for _, x := range slices.Compact([]string{p.From, p.To}) {
				if ref := d.New.Connections[x].Token; unset(ref) {
					notes = append(notes, fmt.Sprintf("The variable %s is not set for this panel. Set it and start the panel again before the first run.", variable(ref)))
				}
			}
			if len(p.Packs) == 0 {
				notes = append(notes, "No checks are chosen, so only the checks in the plan run.")
			}
			if n >= 0 && (was.From != is.From || was.Path != is.Path || was.To != is.To || !slices.Equal(was.Repos, is.Repos)) {
				notes = append(notes, "The project gets a new folder for its data. Finished tasks are found again when they share a repo with it.")
			}
		}
		s.form(v, http.StatusOK, "confirm", map[bool]string{true: "Remove " + name, false: "Save " + name}[gone], map[string]any{"Rows": rows, "Notes": notes, "Gone": gone,
			"Action": "/setup/project", "Fields": carried(v), "Same": len(rows) == 0})
		return
	}
	s.save(v, d, map[string]any{"project": name, "was": was, "is": is, "removed": gone})
}

// carried hands the fields of one step to the next.
func carried(v *visit) (out []diff) {
	for _, k := range slices.Sorted(maps.Keys(v.r.PostForm)) {
		for _, x := range v.r.PostForm[k] {
			if k != "step" {
				out = append(out, diff{What: k, New: x})
			}
		}
	}
	return out
}

func sentence(err error) string {
	return capital(err.Error()) + "."
}

// capital starts a text with a capital letter, but not when it starts with the name of a file.
func capital(t string) string {
	if first, _, _ := strings.Cut(t, " "); t == "" || strings.Contains(first, ".") {
		return t
	}
	return strings.ToUpper(t[:1]) + t[1:]
}

// save asks for the right, records the change and writes the file, in this order: a change that is
// not in the log must not exist.
func (s *server) save(v *visit, d *config.Draft, detail map[string]any, after ...func() error) {
	if !s.allowed(v, ports.AuthRequest{Action: "configure"}) {
		return
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	backup := filepath.Join(s.env.Data, "settings", time.Now().UTC().Format("20060102T150405.000000000")+".yaml")
	if !d.First {
		detail["backup"] = backup
	}
	if _, err := s.log.Append(v.who.ID, "config.changed", "", detail); err != nil {
		s.fail(v.w, err)
		return
	}
	if err := d.Write(backup); err != nil {
		s.log.Append("panel", "config.failed", "", map[string]string{"reason": err.Error()})
		if errors.Is(err, config.ErrChanged) {
			s.say(v.w, http.StatusConflict, sentence(config.ErrChanged))
			return
		}
		s.fail(v.w, err)
		return
	}
	after = append([]func() error{func() error { // every change can end the dark of a project, also one that is taken back later
		recs, err := s.log.Records()
		if err == nil {
			_, err = autonomy.Fall(d.New, recs, s.recorder(v), time.Now())
		}
		return err
	}}, after...)
	for _, f := range after {
		if err := f(); err != nil {
			s.fail(v.w, err)
			return
		}
	}
	s.reload()
	http.Redirect(v.w, v.r, "/setup", http.StatusSeeOther)
}

// kinds are the trackers and forges in one list, because only Jira has a flavor.
var kinds = []struct{ Value, Text string }{{"github", "GitHub"}, {"gitlab", "GitLab"}, {"gitea", "Gitea"}, {"jira cloud", "Jira Cloud"}, {"jira data-center", "Jira Data Center"}, {"linear", "Linear"}}

func kind(c config.Connection) string { return strings.TrimSpace(c.Type + " " + c.Flavor) }

func (s *server) connectionForm(v *visit) {
	c, rev, ok := s.open(v)
	if !ok {
		return
	}
	if c.Extends() {
		s.say(v.w, http.StatusConflict, sentence(config.ErrExtends))
		return
	}
	name := v.r.FormValue("name")
	conn, there := c.Connections[name]
	if name != "" && (!there || conn.Type == "file") {
		s.say(v.w, http.StatusNotFound, "There is no such connection that the panel can change.")
		return
	}
	s.connection(v, http.StatusOK, rev, name, !there, conn, "")
}

func (s *server) connection(v *visit, status int, rev, name string, fresh bool, conn config.Connection, wrong string) {
	title := "Change " + name
	if fresh {
		title = "Add a connection"
	}
	token := variable(conn.Token)
	kept := conn.Token != "" && !strings.HasPrefix(conn.Token, "env:")
	if kept {
		token = ""
	}
	s.form(v, status, "connection", title, map[string]any{"Name": name, "New": fresh, "Revision": rev, "C": conn, "Kind": kind(conn), "Kinds": kinds, "Token": token, "Kept": kept, "Wrong": wrong,
		"Todo": conn.Statuses["todo"], "Review": conn.Statuses["review"], "Done": conn.Statuses["done"]})
}

func (s *server) connectionChange(v *visit) {
	c, _, ok := s.open(v)
	if !ok {
		return
	}
	name, rev, step := field(v, "name"), v.r.PostFormValue("revision"), v.r.PostFormValue("step")
	old, there := c.Connections[name]
	fresh := v.r.PostFormValue("new") != ""
	conn := &config.Connection{URL: field(v, "url"), Path: field(v, "path"), Token: "env:" + field(v, "token")}
	conn.Type, conn.Flavor, _ = strings.Cut(field(v, "kind"), " ")
	if field(v, "token") == "" {
		conn.Token = "" // a file or a command that the config names stays
		if there && !strings.HasPrefix(old.Token, "env:") {
			conn.Token = old.Token
		}
	}
	for _, k := range []string{"todo", "review", "done"} {
		if x := field(v, k); x != "" {
			if conn.Statuses == nil {
				conn.Statuses = map[string]string{}
			}
			conn.Statuses[k] = x
		}
	}
	if step == "back" {
		s.connection(v, http.StatusOK, rev, name, fresh, *conn, "")
		return
	}
	gone := step == "remove" || step == "remove now"
	if gone {
		conn = nil
	}
	err := error(nil)
	if fresh && there {
		err = fmt.Errorf("a connection named %s exists already", name)
	}
	var d *config.Draft
	if err == nil {
		d, err = config.EditConnection(s.current().File, rev, name, conn, s.changes())
	}
	if err != nil {
		if errors.Is(err, config.ErrChanged) || gone {
			s.say(v.w, http.StatusConflict, sentence(err))
			return
		}
		s.connection(v, http.StatusUnprocessableEntity, rev, name, fresh, *conn, sentence(err))
		return
	}
	was, is := d.Old.Connections[name], config.Connection{}
	if !gone {
		is = *conn
	}
	rows := differences(diff{"Kind", kind(was), kind(is)}, diff{"Server", was.Home(), is.Home()}, diff{"Variable with the token", variable(was.Token), variable(is.Token)}, diff{"Place of the tasks", was.Path, is.Path},
		diff{"Name for to do", was.Statuses["todo"], is.Statuses["todo"]}, diff{"Name for review", was.Statuses["review"], is.Statuses["review"]}, diff{"Name for done", was.Statuses["done"], is.Statuses["done"]})
	if was.Home() == is.Home() && was.URL != is.URL {
		rows = append(rows, diff{"Address", "another path on this server", is.URL})
	}
	if step != "save" && step != "remove now" {
		var notes []string
		if !gone {
			if was.Home() != is.Home() || was.Token != is.Token {
				notes = append(notes, fmt.Sprintf("The factory will send the token in %s to %s.", variable(is.Token), is.Home()))
			}
			if unset(is.Token) {
				notes = append(notes, fmt.Sprintf("The variable %s is not set for this panel. Set it and start the panel again before the first run.", variable(is.Token)))
			}
		}
		s.form(v, http.StatusOK, "confirm", map[bool]string{true: "Remove " + name, false: "Save " + name}[gone], map[string]any{"Rows": rows, "Notes": notes, "Gone": gone,
			"Action": "/setup/connection", "Fields": carried(v), "Same": len(rows) == 0})
		return
	}
	shown := func(c config.Connection) map[string]any { // never an address with a login or a command
		return map[string]any{"kind": kind(c), "server": c.Home(), "token": variable(c.Token), "path": c.Path, "statuses": c.Statuses}
	}
	s.save(v, d, map[string]any{"connection": name, "was": shown(was), "is": shown(is), "removed": gone})
}
