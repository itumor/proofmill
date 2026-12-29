package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Missing reports whether there is no settings file at all. One that cannot be read, that has a mistake
// or that is a link to nowhere is not missing: somebody put it there.
func Missing(file string) bool {
	_, err := os.Lstat(file)
	return errors.Is(err, os.ErrNotExist)
}

const firstHeading = "# Written by the first start of the panel. Change it here or on the setup page.\n"

// First makes the first settings file with one connection, one project and one model. The model
// plans and writes, because a ticket without a plan needs both. Without a second model nothing reviews.
// A person merges what the project makes. More than that comes later, from the page Automation or the file.
func First(file, name string, conn Connection, p Project, m Model, changes ...string) (*Draft, error) {
	if !Missing(file) {
		return nil, ErrChanged
	}
	if !connectionName.MatchString(name) {
		return nil, errors.New("the name of a connection has up to 40 letters, digits, - and _")
	}
	p.From, p.To, p.Level = name, name, "propose"
	if err := p.check(); err != nil {
		return nil, err
	}
	if conn.Token == "" {
		return nil, errors.New("the token must be the name of a variable that starts with PROOFMILL_, such as PROOFMILL_GITHUB_TOKEN")
	}
	if conn.Home() == "" {
		return nil, errors.New("the address of the server with the issues and the code is missing")
	}
	d := &Draft{First: true, Old: &Config{}, file: file}
	if err := d.Old.safe(name, Connection{}, conn); err != nil {
		return nil, err
	}
	with := &Config{Connections: map[string]Connection{name: conn}} // the key must not be the token
	models := map[string]Model{"planner": m, "writer": m}
	if err := with.safeModel("writer", Model{}, m, models); err != nil {
		return nil, fmt.Errorf("the model: %w", err)
	}

	top := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	put(top, "version", figure(1))
	c := section(section(top, "connections"), name)
	put(c, "type", text(conn.Type))
	put(c, "url", text(conn.URL))
	put(c, "token", text(conn.Token))
	r := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	put(top, "routes", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{r}})
	put(r, "name", text(p.Name))
	from := section(r, "from")
	put(from, "connection", text(name))
	put(from, "labels", list(p.Labels))
	to := section(r, "to")
	put(to, "connection", text(name))
	put(to, "repos", list(p.Repos))
	put(r, "pack", list(p.Packs))
	put(r, "autonomy", text(p.Level))
	for _, role := range []string{"planner", "writer"} {
		x := section(section(top, "models"), role)
		put(x, "harness", text(m.Harness))
		put(x, "provider", text(m.Provider))
		put(x, "model", text(m.Model))
		put(x, "url", text(m.URL))
		put(x, "key", text(m.Key))
	}

	out := bytes.NewBufferString(firstHeading)
	enc := yaml.NewEncoder(out)
	enc.SetIndent(2)
	if err := enc.Encode(top); err != nil {
		return nil, err
	}
	d.now = out.Bytes()
	beside, err := d.beside()
	if err != nil {
		return nil, err
	}
	defer os.Remove(beside)
	if d.New, err = Load(beside, changes...); err != nil {
		return nil, errors.New(strings.ReplaceAll(err.Error(), beside, "factory.yaml"))
	}
	// Changes that an older factory.yaml left in the data folder would win over what the person sees here.
	if got := d.New; len(got.Changed()) > 0 {
		return nil, fmt.Errorf("the data folder still holds %s of an earlier factory.yaml, which would win over this one. Move it away, or start with another --data", filepath.Base(changes[0]))
	} else if len(got.Routes) != 1 || !got.Routes[0].Project().same(p) || !equal(got.Connections, with.Connections) || !equal(got.Models, models) {
		return nil, errors.New("a field holds something that the file cannot keep as it is")
	}
	return d, d.worse()
}

// Text is the new file.
func (d *Draft) Text() string { return string(d.now) }

// create puts the first file in its place, whole or not at all. A link fails when the name is taken,
// so of two first starts at the same moment one wins, and nothing is ever written over.
// ponytail: this needs a file system with hard links; write with O_EXCL if somebody misses exFAT.
func (d *Draft) create() error {
	name, err := d.beside()
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if err := os.Link(name, d.file); errors.Is(err, os.ErrExist) {
		return ErrChanged
	} else if err != nil {
		return err
	}
	return nil
}
