package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/packs"
)

// firstPage is all that the panel shows while there is no factory.yaml. Only --local comes this far:
// with a login server the file must exist, because it says who may log in.
const firstPage = "/setup/first"

// settle gives the panel its settings when the command found none. One that is to write the first file
// starts with none.
func settle(e *command.Env, local bool) error {
	if e.Config != nil {
		return nil
	}
	c, err := e.Load()
	if err != nil && local && config.Missing(e.File) {
		c, err = &config.Config{}, nil
	}
	e.Config = c
	return err
}

// fresh reports whether there was no settings file yet when the panel looked last.
func (s *server) fresh() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.first
}

// where is the place of the settings file as people know it.
func (s *server) where() string {
	file := s.current().File
	if abs, err := filepath.Abs(file); err == nil {
		return abs
	}
	return file
}

// firstStart asks for one connection, one project and one model, and writes the first settings file.
func (s *server) firstStart(v *visit) {
	if _, _, ok := s.open(v); !ok {
		return
	}
	if !s.fresh() {
		if v.r.Method == "GET" {
			http.Redirect(v.w, v.r, "/setup", http.StatusSeeOther)
			return
		}
		s.say(v.w, http.StatusConflict, "There is a factory.yaml now, so nothing was written. Change it on the setup page.")
		return
	}
	if !config.Missing(s.current().File) { // reload could not use it
		s.say(v.w, http.StatusConflict, "There is a factory.yaml now, but it has a mistake. Run proofmill doctor to see it. The panel writes nothing over it.")
		return
	}
	if v.r.Method == "GET" {
		s.firstForm(v, http.StatusOK, config.Connection{Type: "github"}, config.Project{Labels: []string{"factory"}}, config.Model{}, "")
		return
	}

	conn := config.Connection{Type: field(v, "kind"), URL: field(v, "url"), Token: reference(field(v, "token"))}
	p := config.Project{Name: field(v, "name"), Repos: words(v.r.PostFormValue("repo")), Labels: words(v.r.PostFormValue("labels")), Packs: v.r.PostForm["pack"]}
	m := config.Model{Model: field(v, "model"), URL: field(v, "model_url"), Key: reference(field(v, "key"))}
	m.Harness, m.Provider, _ = strings.Cut(field(v, "runs"), " ")
	step := v.r.PostFormValue("step")
	if step == "back" {
		s.firstForm(v, http.StatusOK, conn, p, m, "")
		return
	}
	var d *config.Draft
	var err error
	switch {
	case len(p.Labels) == 0:
		err = errors.New("name the label that starts a job, so that no other issue does")
	case m.Key == "" && field(v, "key") != "":
		err = errors.New("the key must be the name of a variable that starts with PROOFMILL_, such as PROOFMILL_MODEL_KEY")
	default:
		d, err = config.First(s.current().File, conn.Type, conn, p, m, s.changes())
	}
	if errors.Is(err, config.ErrChanged) {
		s.say(v.w, http.StatusConflict, sentence(err))
		return
	} else if err != nil {
		s.firstForm(v, http.StatusUnprocessableEntity, conn, p, m, sentence(err))
		return
	}
	if step == "save" {
		s.save(v, d, map[string]any{"first": true, "connection": conn.Type, "server": conn.Home(), "token": variable(conn.Token), "project": d.New.Routes[0].Project(), "is": tuned(d.New)})
		return
	}
	notes := []string{fmt.Sprintf("The factory will send the token in %s to %s.", variable(conn.Token), conn.Home())}
	if m.Key != "" {
		notes = append(notes, fmt.Sprintf("The factory will send the key in %s to %s.", variable(m.Key), m.Home()))
	}
	for _, ref := range []string{conn.Token, m.Key} {
		if unset(ref) {
			notes = append(notes, fmt.Sprintf("The variable %s is not set for this panel. Set it and start the panel again before the first run.", variable(ref)))
		}
	}
	if !unset(m.Key) { // without its key no model works, and the line above says so
		if err := works(d.New, "writer"); err != nil {
			notes = append(notes, "No job can work with this model yet: "+err.Error()+".")
		}
	}
	if len(p.Packs) == 0 {
		notes = append(notes, "No checks are chosen, so only the checks in the plan run.")
	}
	notes = append(notes, "This model plans and writes. No second model reviews the change until you give the reviewer another one on the setup page.")
	s.form(v, http.StatusOK, "first-check", "Write factory.yaml", map[string]any{"Where": s.where(), "Text": d.Text(), "Notes": notes, "Fields": carried(v)})
}

var ownVariable = regexp.MustCompile(`^PROOFMILL_[A-Z0-9_]+$`)

// reference points at a variable. A name that cannot be right may be the token itself, so it goes no
// further: not into an answer, a page or the log.
func reference(name string) string {
	if !ownVariable.MatchString(name) {
		return ""
	}
	return "env:" + name
}

func (s *server) firstForm(v *visit, status int, conn config.Connection, p config.Project, m config.Model, wrong string) {
	type choice struct {
		Value, Text string
		On          bool
	}
	var forges, runs, checks []choice
	for _, k := range kinds { // one connection both reads the tasks and takes the code
		if slices.Contains(config.Forges, k.Value) && slices.Contains(config.Trackers, k.Value) {
			forges = append(forges, choice{k.Value, k.Text, k.Value == conn.Type})
		}
	}
	for _, x := range config.Pairs() {
		runs = append(runs, choice{x[0] + " " + x[1], described(config.Model{Harness: x[0], Provider: x[1]}), x[0] == cmp.Or(m.Harness, "claude-code") && x[1] == cmp.Or(m.Provider, "anthropic")})
	}
	for _, name := range packs.Builtin() {
		checks = append(checks, choice{name, name, slices.Contains(p.Packs, name)})
	}
	s.form(v, status, "first", "Set up the factory", map[string]any{"Where": s.where(), "Wrong": wrong, "Kinds": forges, "Runs": runs, "Packs": checks,
		"C": conn, "P": p, "M": m, "Token": variable(conn.Token), "Key": variable(m.Key), "Repo": strings.Join(p.Repos, ", "), "Labels": strings.Join(p.Labels, ", ")})
}
