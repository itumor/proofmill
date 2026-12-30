package intake

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/domain"
)

// ticketFile is the format of one file in a connection of type file.
type ticketFile struct {
	Key    string    `yaml:"key" json:"key"`
	Title  string    `yaml:"title" json:"title"`
	Body   string    `yaml:"body" json:"body"`
	Author string    `yaml:"author" json:"author"`
	Labels []string  `yaml:"labels" json:"labels"`
	Plan   *planText `yaml:"plan" json:"plan,omitempty"`
	// Schedule makes a new ticket every period.
	Schedule *schedule `yaml:"schedule" json:"schedule,omitempty"`

	file string
}

type files struct {
	repos   []string
	tickets map[string]ticketFile
	all     map[string]ticketFile // also those without the labels of the route
}

func newFiles(e ports.Env, conn config.Connection) (*files, error) {
	dir := conn.Path
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Config.Dir, dir)
	}
	list, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) { // no tickets yet, or a wrong path
		fmt.Fprintf(os.Stderr, "the ticket folder %s does not exist\n", dir)
	} else if err != nil {
		return nil, fmt.Errorf("cannot read the ticket folder: %w", err)
	}
	f := &files{repos: e.Route.To.Repos, tickets: map[string]ticketFile{}, all: map[string]ticketFile{}}
	for _, entry := range list {
		name := filepath.Join(dir, entry.Name())
		if ext := filepath.Ext(name); ext != ".yaml" && ext != ".json" || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		t, err := readTicket(name)
		if err == nil && t.Schedule != nil {
			var due bool
			if due, err = t.next(name); err == nil && !due {
				continue
			}
		}
		if err == nil && f.tickets[t.Key].Key != "" {
			err = fmt.Errorf("ticket %s exists twice", t.Key)
		}
		if err != nil {
			// One bad file must not stop the others, but it must leave a trace.
			if err := e.Record("ticket.refused", filepath.Base(name), map[string]string{"reason": err.Error()}); err != nil {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "ticket file %s refused: %v\n", filepath.Base(name), err)
			continue
		}
		if !slices.ContainsFunc(e.Route.From.Labels, func(l string) bool { return !slices.Contains(t.Labels, l) }) {
			f.tickets[t.Key], f.all[t.Key] = t, t
		} else if _, ok := f.all[t.Key]; !ok {
			f.all[t.Key] = t
		}
	}
	return f, nil
}

func readTicket(file string) (ticketFile, error) {
	t := ticketFile{file: filepath.Base(file)}
	b, err := os.ReadFile(file)
	if err != nil {
		return t, err
	}
	if filepath.Ext(file) == ".json" {
		err = readJSON(b, &t)
	} else {
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err = dec.Decode(&t); err == nil && dec.Decode(new(any)) != io.EOF {
			err = errors.New("a file holds one ticket")
		}
	}
	if err != nil {
		return t, err
	}
	if t.Title == "" || t.Author == "" {
		return t, errors.New("a ticket needs a title and an author")
	}
	if !validKey.MatchString(t.Key) {
		return t, fmt.Errorf("ticket key %q is not usable as a branch name", t.Key)
	}
	return t, nil
}

// readJSON takes one object without unknown fields. The YAML reader is no help here: it refuses
// some valid JSON and changes some more.
func readJSON(b []byte, to any) error {
	if !utf8.Valid(b) {
		return errors.New("the text is not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(to); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("there is text after the ticket")
	}
	return nil
}

func (f *files) Workflow(dir string) (map[string]any, error) {
	issues := []map[string]any{}
	for _, t := range f.tickets {
		issues = append(issues, map[string]any{"id": t.Key, "identifier": t.Key, "title": t.Title,
			"description": t.Body, "state": "To Do", "labels": t.Labels, "url": "file:" + t.file})
	}
	b, err := json.Marshal(issues)
	if err != nil {
		return nil, err
	}
	list := filepath.Join(dir, "issues.json")
	return map[string]any{
		"tracker": map[string]any{"kind": "file", "active_states": []string{"To Do"}, "terminal_states": []string{"Done"}, "handoff_state": "Review"},
		"file":    map[string]any{"path": list},
	}, os.WriteFile(list, b, 0o600)
}

func (f *files) Ticket(_ context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	t, ok := f.tickets[issue.Identifier]
	if !ok {
		return contract.Ticket{}, nil, ports.Final(fmt.Errorf("no ticket %s", issue.Identifier))
	}
	out := contract.Ticket{Key: t.Key, Title: t.Title, Body: t.Body, Author: t.Author, URL: "file:" + t.file, Labels: t.Labels}
	written, err := planInText(t.Body)
	if err != nil {
		return out, nil, ports.Final(err)
	}
	if t.Plan != nil && written != nil {
		return out, nil, ports.Final(errors.New("the ticket has more than one plan"))
	}
	p, err := cmp.Or(t.Plan, written).plan(f.repos)
	return out, p, ports.Final(err)
}

// FindTicket looks up a ticket that a label names. A file is never closed.
func (f *files) FindTicket(_ context.Context, key string) (ports.Found, error) {
	t, ok := f.all[key]
	if !ok {
		for _, k := range slices.Sorted(maps.Keys(f.all)) {
			if strings.EqualFold(k, key) {
				t, ok = f.all[k], true
				break
			}
		}
	}
	if !ok {
		return ports.Found{}, fmt.Errorf("%w: no ticket file has the key %s", ports.ErrNotFound, key)
	}
	return ports.Found{Key: t.Key, Labels: t.Labels}, nil
}

// schedule repeats a ticket. Times are UTC, and weeks start on Monday.
type schedule struct {
	Every time.Duration `yaml:"every"` // for example 24h
	At    time.Duration `yaml:"at"`    // offset in the period, for example 3h
}

var now = time.Now

// next turns a scheduled ticket into the one of the current period. Its key holds the time, so that
// polling again finds the same ticket. Missed periods are not made up. The first ticket comes at
// the first time after the file was written.
func (t *ticketFile) next(file string) (due bool, err error) {
	s := t.Schedule
	if s.Every < time.Minute || s.At < 0 || s.At >= s.Every {
		return false, errors.New("a schedule needs every (at least 1m) and an at below every")
	}
	info, err := os.Stat(file)
	if err != nil {
		return false, err
	}
	at := now().UTC().Add(-s.At).Truncate(s.Every).Add(s.At)
	if !at.After(info.ModTime()) {
		return false, nil
	}
	if t.Key += at.Format("-20060102-1504"); !validKey.MatchString(t.Key) {
		return false, fmt.Errorf("the key %s of a scheduled ticket is too long", t.Key)
	}
	return true, nil
}
