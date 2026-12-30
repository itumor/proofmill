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
	"sync"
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
	env  ports.Env
	conn config.Connection

	mu      sync.Mutex
	tickets map[string]ticketFile
	all     map[string]ticketFile // also those without the labels of the route
	refused map[string]string     // why, by file, so that the log says it once
	list    string                // what the orchestrator reads; empty before Workflow
}

func newFiles(e ports.Env, conn config.Connection) (*files, error) {
	f := &files{env: e, conn: conn, tickets: map[string]ticketFile{}, all: map[string]ticketFile{}, refused: map[string]string{}}
	if err := f.read(); err != nil {
		return nil, err
	}
	return f, nil
}

// Again reads the folder again and gives the orchestrator the tickets that are new. A ticket that it has
// stays as it was, also when its file changed or is gone, because its job may be at work.
func (f *files) Again() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.read(); err != nil {
		return err
	}
	return f.write()
}

// read adds the tickets of the folder that f does not have.
func (f *files) read() error {
	dir := f.conn.Path
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(f.env.Config.Dir, dir)
	}
	list, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) { // no tickets yet, or a wrong path
		fmt.Fprintf(os.Stderr, "the ticket folder %s does not exist\n", dir)
	} else if err != nil {
		return fmt.Errorf("cannot read the ticket folder: %w", err)
	}
	tickets, all := map[string]ticketFile{}, map[string]ticketFile{}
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
		if err == nil && tickets[t.Key].Key != "" {
			err = fmt.Errorf("ticket %s exists twice", t.Key)
		}
		if err != nil {
			if f.refused[entry.Name()] == err.Error() {
				continue
			}
			// One bad file must not stop the others, but it must leave a trace.
			if err := f.env.Record("ticket.refused", entry.Name(), map[string]string{"reason": err.Error()}); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "ticket file %s refused: %v\n", entry.Name(), err)
			f.refused[entry.Name()] = err.Error()
			continue
		}
		if !slices.ContainsFunc(f.env.Route.From.Labels, func(l string) bool { return !slices.Contains(t.Labels, l) }) {
			tickets[t.Key], all[t.Key] = t, t
		} else if _, ok := all[t.Key]; !ok {
			all[t.Key] = t
		}
	}
	for key, t := range all {
		if _, has := f.tickets[key]; !has {
			f.all[key] = t
		}
	}
	for key, t := range tickets {
		if _, has := f.tickets[key]; !has {
			f.tickets[key] = t
		}
	}
	return nil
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
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = filepath.Join(dir, "issues.json")
	return map[string]any{
		"tracker": map[string]any{"kind": "file", "active_states": []string{"To Do"}, "terminal_states": []string{"Done"}, "handoff_state": "Review"},
		"file":    map[string]any{"path": f.list},
	}, f.write()
}

// write gives the orchestrator the tickets. It may read the list at any moment, so the list changes at once.
func (f *files) write() error {
	issues := []map[string]any{}
	for _, t := range f.tickets {
		issues = append(issues, map[string]any{"id": t.Key, "identifier": t.Key, "title": t.Title,
			"description": t.Body, "state": "To Do", "labels": t.Labels, "url": "file:" + t.file})
	}
	b, err := json.Marshal(issues)
	if err != nil {
		return err
	}
	part := f.list + ".part"
	if err := os.WriteFile(part, b, 0o600); err != nil {
		return err
	}
	return os.Rename(part, f.list)
}

func (f *files) Ticket(_ context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error) {
	f.mu.Lock()
	t, ok := f.tickets[issue.Identifier]
	f.mu.Unlock()
	if !ok {
		return contract.Ticket{}, nil, ports.Final(fmt.Errorf("no ticket %s", issue.Identifier))
	}
	out := contract.Ticket{Key: t.Key, Title: t.Title, Body: t.Body, Author: t.Author, URL: "file:" + t.file, Labels: t.Labels}
	p, err := t.plan(f.env.Route.To.Repos)
	return out, p, ports.Final(err)
}

// plan returns the plan of the file or of its text, or nil when a person wrote none.
func (t ticketFile) plan(repos []string) (*contract.Plan, error) {
	written, err := planInText(t.Body)
	if err != nil {
		return nil, err
	}
	if t.Plan != nil && written != nil {
		return nil, errors.New("the ticket has more than one plan")
	}
	return cmp.Or(t.Plan, written).plan(repos)
}

// FindTicket looks up a ticket that a label names. A file is never closed.
func (f *files) FindTicket(_ context.Context, key string) (ports.Found, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
