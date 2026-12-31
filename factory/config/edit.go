package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Project is the part of a route that people change in the panel. Everything else of the route, such
// as an engine of its own, stays as the file has it.
type Project struct {
	Name   string   `json:"name"`
	From   string   `json:"from"`
	Path   string   `json:"path"`
	Labels []string `json:"labels"`
	Query  string   `json:"query"`
	To     string   `json:"to"`
	Repos  []string `json:"repos"` // in the order in which their requests are merged
	Packs  []string `json:"packs"`
	Level  string   `json:"level"` // observe or propose; "" leaves what the file says
	// How often a job tries again after a failure. nil leaves it to limits.repair_rounds.
	Recover *int `json:"recover,omitempty"`
}

// ErrRecover says which numbers of tries a project can have.
var ErrRecover = fmt.Errorf("how often a project tries to recover must be a whole number from 0 to %d", MaxRecover)

// Project returns the part of r that people change.
func (r Route) Project() Project {
	p := Project{Name: r.Name, From: r.From.Connection, Path: r.From.Path, Labels: r.From.Labels, Query: r.From.Query, To: r.To.Connection, Repos: r.To.Repos, Packs: r.Pack, Recover: r.Recover}
	if len(r.To.Order) > 0 {
		p.Repos = r.To.Order
	}
	if r.AutoMode || r.WantsDark() {
		return p // it merges alone, whatever the level says
	}
	switch l := r.Autonomy.(type) {
	case nil:
		p.Level = "propose"
	case string:
		if l == "observe" || l == "propose" {
			p.Level = l
		}
	}
	return p
}

// Draft is a changed settings file that passed every check and is not in its place yet.
type Draft struct {
	Old, New *Config
	Apart    bool // it changes the changes file, and factory.yaml stays as it is
	First    bool // there was no factory.yaml
	file     string
	raw, now []byte
}

// ErrChanged says that somebody else changed the file since the page was opened.
var ErrChanged = errors.New("factory.yaml changed since you opened this page")

// Revision names the content of the file, of the changes that lie over it and of the file that it
// extends. A page counts the projects of both files, so a new one in the base makes the page old.
func Revision(file string, changes ...string) (string, error) {
	b, err := os.ReadFile(file)
	h := sha256.Sum256(b)
	for _, name := range changes {
		over, err2 := os.ReadFile(name)
		if errors.Is(err2, os.ErrNotExist) {
			continue
		}
		err = errors.Join(err, err2)
		h = sha256.Sum256(append(h[:], over...))
	}
	doc, _ := document(b) // Load says what is wrong with a broken file or a missing base
	top, _ := doc.(map[string]any)
	if ref, _ := top["extends"].(string); ref != "" {
		if base, err := os.ReadFile(basePath(file, ref)); err == nil {
			h = sha256.Sum256(append(h[:], base...))
		}
	}
	return hex.EncodeToString(h[:]), err
}

// FromBase reports whether route i comes from the file that this one extends.
func (c *Config) FromBase(i int) bool { return i >= 0 && i < c.based }

// Extends reports whether the file extends another one, so EditConnection refuses every change.
func (c *Config) Extends() bool { return c.extends }

// EditProject changes route i of all routes. An index of -1 adds a project, and a nil p removes one.
// In a file that extends another one, only the routes of the file itself can change.
func EditProject(file, revision string, i int, p *Project, changes ...string) (*Draft, error) {
	if p != nil {
		if err := p.check(); err != nil {
			return nil, err
		}
	}
	d, err := draft(file, revision, changes, func(top *yaml.Node, old *Config) error {
		if old.FromBase(i) {
			return ErrBase
		}
		routes := child(top, "routes")
		if child(top, "extends") != nil && i < 0 && (routes == nil || len(routes.Content) == 0 && routes.Kind != yaml.AliasNode) {
			if routes == nil {
				routes = &yaml.Node{}
				top.Content = append(top.Content, text("routes"), routes)
			}
			routes.Kind, routes.Tag, routes.Value, routes.Style = yaml.SequenceNode, "!!seq", "", 0 // all projects come from the base so far
		}
		at := i - old.based // the place in this file
		if routes == nil || routes.Kind != yaml.SequenceNode || i < -1 || i >= 0 && at >= len(routes.Content) || p == nil && i < 0 {
			return errors.New("the file has no such project")
		}
		if p == nil {
			if len(old.Routes) == 1 {
				return errors.New("this is the last project, and the factory needs one")
			}
			routes.Content = slices.Delete(routes.Content, at, at+1)
			return nil
		}
		if i < 0 {
			routes.Content = append(routes.Content, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
			at = len(routes.Content) - 1
		} else if p.Level == "" && !old.Routes[i].Project().named(p.Name).same(*p) {
			// It may merge alone. The page must not carry that right to another repo or to fewer checks.
			return errors.New("this project may merge without a person, so only its name can change here. Choose a level first, or change the file")
		} else if !slices.Equal(old.Routes[i].To.Order, p.Repos) {
			put(child(routes.Content[at], "to"), "order", nil) // the page shows one list in one order
		}
		r := routes.Content[at]
		put(r, "name", text(p.Name))
		from := section(r, "from")
		put(from, "connection", text(p.From))
		put(from, "path", text(p.Path))
		put(from, "labels", list(p.Labels))
		put(from, "query", text(p.Query))
		to := section(r, "to")
		put(to, "connection", text(p.To))
		if child(to, "order") == nil {
			put(to, "repos", list(p.Repos))
		}
		put(r, "pack", list(p.Packs))
		put(r, "recover", whole(p.Recover))
		if p.Level != "" { // a person merges at both levels
			put(r, "auto_mode", nil)
			put(r, "mode", nil)
		}
		if p.Level != "" && !(p.Level == "propose" && child(r, "autonomy") == nil) {
			put(r, "autonomy", text(p.Level))
		}
		return nil
	})
	if err != nil {
		return nil, err
	} else if !writable(file) {
		return nil, errReadOnly
	}
	// Whatever YAML can do, such as an anchor that two places share, nothing else may change.
	was, is := slices.Clone(d.Old.Routes), slices.Clone(d.New.Routes)
	if i >= 0 && i < len(was) {
		was = slices.Delete(was, i, i+1)
	}
	if p != nil {
		at := i
		if at < 0 || at >= len(is) {
			at = len(is) - 1
		}
		if got := is[at].Project(); !got.same(*p) {
			return nil, errByHand
		}
		is = slices.Delete(is, at, at+1)
	}
	if !equal(was, is) || !equal(d.Old.Connections, d.New.Connections) || !d.rest() {
		return nil, errByHand
	}
	return d, nil
}

// EditConnection adds or changes a connection, or removes it when to is nil. Fields that people do
// not change in the panel, such as ca_file and approver, stay.
func EditConnection(file, revision, name string, to *Connection, changes ...string) (*Draft, error) {
	if !connectionName.MatchString(name) {
		return nil, errors.New("the name of a connection has up to 40 letters, digits, - and _")
	}
	d, err := draft(file, revision, changes, func(top *yaml.Node, old *Config) error {
		if child(top, "extends") != nil {
			return ErrExtends
		}
		before, exists := old.Connections[name]
		all := child(top, "connections")
		if all == nil || all.Kind != yaml.MappingNode {
			return errByHand
		}
		if to == nil {
			if !exists {
				return errors.New("the file has no such connection")
			}
			if n := old.uses(name); n != "" {
				return fmt.Errorf("the project %s uses this connection", n)
			}
			put(all, name, nil)
			return nil
		}
		if err := old.safe(name, before, *to); err != nil {
			return err
		}
		c := section(all, name)
		put(c, "type", text(to.Type))
		put(c, "flavor", text(to.Flavor))
		put(c, "url", text(to.URL))
		put(c, "token", text(to.Token))
		put(c, "path", text(to.Path))
		if len(to.Statuses) == 0 {
			put(c, "statuses", nil)
			return nil
		}
		s := section(c, "statuses")
		for _, k := range []string{"todo", "review", "done"} {
			put(s, k, text(to.Statuses[k]))
		}
		return nil
	})
	if err != nil {
		return nil, err
	} else if !writable(file) {
		return nil, errReadOnly
	}
	was, is := maps.Clone(d.Old.Connections), maps.Clone(d.New.Connections)
	delete(was, name)
	delete(is, name)
	if !equal(was, is) || !equal(d.Old.Routes, d.New.Routes) || !d.rest() {
		return nil, errByHand
	}
	if to != nil {
		got, want := d.New.Connections[name], *to
		want.CAFile, want.Approver = got.CAFile, got.Approver
		if !equal(got, want) {
			return nil, errByHand
		}
	}
	return d, nil
}

var (
	// ErrBase says that a project stands in the file that this one extends.
	ErrBase        = errors.New("this project comes from the base, so it can only change there")
	ErrExtends     = errors.New("this file extends another one, so change it by hand")
	errReadOnly    = errors.New("the panel cannot write factory.yaml here, so change it where it comes from, such as the values of the chart")
	errByHand      = errors.New("the file is written in a way that the panel cannot change safely, so change it by hand")
	connectionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)
	repoPath       = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)+$`)
	ownVariable    = regexp.MustCompile(`^env:PROOFMILL_[A-Z0-9_]+$`)
)

func (p Project) check() error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("the project needs a name")
	}
	for _, s := range slices.Concat([]string{p.Name, p.From, p.Path, p.Query, p.To}, p.Labels, p.Repos, p.Packs) {
		if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return errors.New("a field holds a character that nobody can see")
		}
	}
	if len(p.Repos) == 0 {
		return errors.New("name at least one repo for the code")
	}
	for i, r := range p.Repos {
		if !repoPath.MatchString(r) {
			return fmt.Errorf("%q is not the plain name of a repo, like owner/name", r)
		}
		if slices.ContainsFunc(p.Repos[:i], func(o string) bool { return strings.EqualFold(o, r) }) {
			return fmt.Errorf("the repo %s stands there twice", r)
		}
	}
	if p.Level != "" && p.Level != "observe" && p.Level != "propose" {
		return errors.New("here a project gets the level observe or propose. More stands on its page Automation")
	}
	if p.Recover != nil && (*p.Recover < 0 || *p.Recover > MaxRecover) {
		return ErrRecover
	}
	return nil
}

func (p Project) named(name string) Project { p.Name = name; return p }

func (p Project) same(q Project) bool {
	none := func(p Project) Project { // an empty list and no list are the same
		for _, l := range []*[]string{&p.Labels, &p.Repos, &p.Packs} {
			if len(*l) == 0 {
				*l = nil
			}
		}
		return p
	}
	return equal(none(p), none(q))
}

// uses names a project that reads or writes through a connection, or "".
func (c *Config) uses(connection string) string {
	for i, r := range c.Routes {
		if r.From.Connection == connection || r.To.Connection == connection {
			if r.Name != "" {
				return r.Name
			}
			return fmt.Sprint(i + 1)
		}
	}
	return ""
}

// safe keeps a secret of the factory from a server that it does not belong to. Whoever may change a
// connection may not read the environment of the factory with it.
func (c *Config) safe(name string, before, to Connection) error {
	if to.Type == "file" {
		return errors.New("a connection to a folder can only be changed in the file")
	}
	for _, s := range []string{to.URL, to.Path, to.Statuses["todo"], to.Statuses["review"], to.Statuses["done"]} {
		if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return errors.New("a field holds a character that nobody can see")
		}
	}
	if to.URL != before.URL && to.URL != "" {
		u, err := url.Parse(to.URL)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("the address must look like https://git.example.com, without a login in it")
		}
		ip := net.ParseIP(u.Hostname())
		local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
		if u.Scheme != "https" && !(u.Scheme == "http" && local) {
			return errors.New("the address must start with https://, because the token goes there")
		}
	}
	if before.Approver != "" && (home(to) != home(before) || to.Type != before.Type) {
		return errors.New("this connection has a second account (approver), and its token must not go to another server, so change or remove it in the file first")
	}
	if to.Token == before.Token && to.URL == before.URL && to.Type == before.Type {
		return nil
	}
	if name := c.approves(to.Token); name != "" {
		return fmt.Errorf("this variable holds the token of the second account of the connection %s, which only approves, so use a variable of its own", name)
	}
	if to.Token != before.Token && !ownVariable.MatchString(to.Token) {
		return errors.New("the token must be the name of a variable that starts with PROOFMILL_, such as PROOFMILL_GITHUB_TOKEN")
	}
	for other, o := range c.Connections {
		if other != name && o.Token == to.Token && home(o) != home(to) {
			return fmt.Errorf("the connection %s sends this token to another server, so give this one a token of its own", other)
		}
	}
	for _, m := range c.Models {
		if m.Key == to.Token {
			return errors.New("this variable holds the key of a model, and it must not go to a tracker or a forge")
		}
	}
	if c.inFeature(to.Token) {
		return errors.New("a feature uses this variable already, and it must not go to a tracker or a forge")
	}
	return nil
}

// approves names the connection whose second account has this reference, or "".
func (c *Config) approves(ref string) string {
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		if ref != "" && c.Connections[name].Approver == ref {
			return name
		}
	}
	return ""
}

// inFeature reports whether the settings of a feature or of the panel hold this reference.
func (c *Config) inFeature(ref string) bool {
	found := c.Panel.Login.Password == ref
	var look func(v any)
	look = func(v any) {
		switch v := v.(type) {
		case string:
			found = found || strings.Contains(v, ref)
		case []any:
			for _, x := range v {
				look(x)
			}
		case map[string]any:
			for _, x := range v {
				look(x)
			}
		}
	}
	for _, f := range c.Features {
		look(f.Settings)
	}
	return found
}

// home is the server to which a connection sends its token.
func home(c Connection) string {
	u, err := url.Parse(c.URL)
	if c.URL == "" || err != nil {
		return c.Type
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// Home is the server to which the token of c goes, for people.
func (c Connection) Home() string {
	if u, err := url.Parse(c.URL); err == nil && u.Host != "" {
		return u.Host // the address may hold a password
	}
	return map[string]string{"github": "github.com", "gitlab": "gitlab.com", "linear": "api.linear.app"}[c.Type]
}

// Server names the server behind c in one way, however the address is written.
func (c Connection) Server() string {
	host := strings.ToLower(c.Home())
	u, err := url.Parse(c.URL)
	if err != nil {
		return host
	}
	return strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[u.Scheme]) + strings.TrimRight(u.Path, "/")
}

func equal(a, b any) bool {
	x, err := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err == nil && err2 == nil && bytes.Equal(x, y)
}

// rest reports whether everything besides connections and routes is as before.
func (d *Draft) rest() bool {
	other := func(c *Config) any {
		return []any{c.Features, c.Models, c.Limits, c.ExtraProtected, c.Panel}
	}
	return equal(other(d.Old), other(d.New))
}

func draft(file, revision string, changes []string, change func(top *yaml.Node, old *Config) error) (*Draft, error) {
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}
	d := &Draft{file: file}
	if d.raw, err = os.ReadFile(file); err != nil {
		return nil, err
	}
	if now, err := Revision(file, changes...); err != nil {
		return nil, err
	} else if now != revision {
		return nil, ErrChanged
	}
	if d.Old, err = Load(file, changes...); err != nil {
		return nil, errors.New("the file has a mistake already, so correct it by hand first")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(d.raw, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errByHand
	}
	top := doc.Content[0]
	if err := change(top, d.Old); err != nil {
		return nil, err
	}
	if d.now, err = write(d.raw, &doc); err != nil {
		return nil, err
	}
	name, err := d.beside()
	if err != nil {
		return nil, err
	}
	defer os.Remove(name)
	if d.New, err = Load(name, changes...); err != nil {
		return nil, errors.New(strings.ReplaceAll(err.Error(), name, "factory.yaml"))
	}
	return d, d.worse()
}

var numbered = regexp.MustCompile(`^Route \d+ `)

// worse names a problem that the old settings did not have. The number of a project is no part of the
// problem, because it changes when a project before it goes away.
func (d *Draft) worse() error {
	was := map[string]int{}
	for _, p := range d.Old.Problems() {
		was[numbered.ReplaceAllString(p, "")]++
	}
	for _, p := range d.New.Problems() {
		same := numbered.ReplaceAllString(p, "")
		if was[same]--; was[same] < 0 {
			return errors.New(strings.TrimSuffix(p, "."))
		}
	}
	return nil
}

// beside writes the new text next to the file, so that relative paths in it mean the same and the
// change of name at the end happens at once.
func (d *Draft) beside() (string, error) {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(d.file); err == nil {
		mode = info.Mode().Perm()
	} else if !d.Apart && !d.First || !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(d.file), ".factory-*.yaml")
	if err != nil && d.Apart {
		return "", errors.New("the panel can write neither factory.yaml nor the data folder")
	} else if err != nil && d.First {
		return "", errors.New("the panel cannot write in the folder of factory.yaml, so start it in one where it can")
	} else if err != nil {
		return "", errors.New("the panel cannot write next to factory.yaml, so change the file at the place it comes from")
	}
	_, err = f.Write(d.now)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Write puts the new file in its place and keeps the old one as backup.
func (d *Draft) Write(backup string) error {
	if d.First {
		return d.create()
	}
	if b, err := os.ReadFile(d.file); err != nil && !(d.Apart && errors.Is(err, os.ErrNotExist)) || !bytes.Equal(b, d.raw) {
		return errors.Join(ErrChanged, err)
	}
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(backup, d.raw, 0o600); err != nil {
		return err
	}
	if d.Apart && len(d.now) == 0 { // nothing differs from factory.yaml any more
		if err := os.Remove(d.file); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	name, err := d.beside()
	if err != nil {
		return err
	}
	if err := os.Rename(name, d.file); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func child(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// section returns the block key of m and makes it when it is missing.
func section(m *yaml.Node, key string) *yaml.Node {
	if c := child(m, key); c != nil && c.Kind == yaml.MappingNode {
		return c
	}
	c := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	put(m, key, c)
	return c
}

// put sets key of m to v, or removes it when v is nil. An equal value stays as it is written.
func put(m *yaml.Node, key string, v *yaml.Node) {
	if m == nil {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != key {
			continue
		}
		if v == nil {
			m.Content = slices.Delete(m.Content, i, i+2)
			return
		}
		var a, b any
		if m.Content[i+1].Decode(&a) == nil && v.Decode(&b) == nil && equal(a, b) {
			return
		}
		v.LineComment, v.FootComment = m.Content[i+1].LineComment, m.Content[i+1].FootComment
		m.Content[i+1] = v
		return
	}
	if v != nil {
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
	}
}

func text(s string) *yaml.Node {
	if s == "" {
		return nil
	}
	n := &yaml.Node{}
	n.SetString(s)
	return n
}

func whole(n *int) *yaml.Node {
	if n == nil {
		return nil
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(*n)}
}

func list(l []string) *yaml.Node {
	if len(l) == 0 {
		return nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, s := range l {
		n.Content = append(n.Content, text(s))
	}
	return n
}
