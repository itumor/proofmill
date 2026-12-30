package intake

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/config"
)

// Task is one draft of a ticket. It is not a ticket: nothing here writes one.
type Task struct {
	Key   string   `yaml:"key"`
	Title string   `yaml:"title"`
	Repo  string   `yaml:"repo"`
	After []string `yaml:"after"` // the keys of the tasks it waits for
}

// Tasks reads an objective with its draft tasks and checks them against the routes. It returns each task
// after those it waits for, and otherwise in the order of the text.
func Tasks(text []byte, routes []config.Route) ([]Task, error) {
	var doc struct {
		Objective string `yaml:"objective"`
		Tasks     []Task `yaml:"tasks"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && err != io.EOF { // an empty text has no objective
		return nil, fmt.Errorf("the tasks cannot be read: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("a file holds one objective with its tasks, and nothing after it")
	}
	if strings.TrimSpace(doc.Objective) == "" {
		return nil, errors.New("the objective is missing")
	}
	if len(doc.Tasks) == 0 {
		return nil, errors.New("the objective has no tasks")
	}
	byKey := map[string]Task{}
	for i, t := range doc.Tasks {
		if !validKey.MatchString(t.Key) {
			return nil, fmt.Errorf("task %d: key %q is not usable as a branch name", i+1, t.Key)
		}
		if _, ok := byKey[t.Key]; ok {
			return nil, fmt.Errorf("two tasks have the key %s", t.Key)
		}
		if t.Repo == "" {
			return nil, fmt.Errorf("task %s has no repo", t.Key)
		}
		byKey[t.Key] = t
	}
	for _, t := range doc.Tasks {
		for i, k := range t.After {
			if _, ok := byKey[k]; !ok {
				return nil, fmt.Errorf("task %s waits for %q, which is no task of this file", t.Key, k)
			}
			if slices.Contains(t.After[:i], k) {
				return nil, fmt.Errorf("task %s names %s twice in after", t.Key, k)
			}
		}
	}
	sorted, err := inOrder(doc.Tasks, byKey)
	if err != nil {
		return nil, err
	}
	if err := fitRoute(doc.Tasks, byKey, routes); err != nil {
		return nil, err
	}
	return sorted, nil
}

// inOrder takes the first task that waits for nothing any more, again and again.
func inOrder(tasks []Task, byKey map[string]Task) ([]Task, error) {
	var out []Task
	done := map[string]bool{}
	waits := func(k string) bool { return !done[k] }
	for len(out) < len(tasks) {
		i := slices.IndexFunc(tasks, func(t Task) bool { return !done[t.Key] && !slices.ContainsFunc(t.After, waits) })
		if i < 0 {
			return nil, cycle(tasks, byKey, done)
		}
		done[tasks[i].Key] = true
		out = append(out, tasks[i])
	}
	return out, nil
}

// cycle names a cycle among the tasks that are not done. Each of them waits for another one that is not
// done, so whoever follows these waits comes back to a task that was already seen.
func cycle(tasks []Task, byKey map[string]Task, done map[string]bool) error {
	open := func(k string) bool { return !done[k] }
	at := tasks[slices.IndexFunc(tasks, func(t Task) bool { return open(t.Key) })].Key
	var path []string
	for !slices.Contains(path, at) {
		path = append(path, at)
		after := byKey[at].After
		at = after[slices.IndexFunc(after, open)]
	}
	path = append(path[slices.Index(path, at):], at)
	return fmt.Errorf("these tasks wait for each other: %s", strings.Join(path, " waits for "))
}

// fitRoute looks for one route that holds every repo and whose order no wait goes against.
func fitRoute(tasks []Task, byKey map[string]Task, routes []config.Route) error {
	var against error
	for i, r := range routes {
		if slices.ContainsFunc(tasks, func(t Task) bool { return !slices.Contains(r.To.Repos, t.Repo) }) {
			continue
		}
		err := keepsOrder(tasks, byKey, r)
		if err == nil {
			return nil
		}
		if against == nil {
			against = fmt.Errorf("route %d: %w", i+1, err)
		}
	}
	if against != nil {
		return against
	}
	var repos []string
	for _, t := range tasks {
		if !slices.ContainsFunc(routes, func(r config.Route) bool { return slices.Contains(r.To.Repos, t.Repo) }) {
			if len(routes) == 1 {
				return fmt.Errorf("task %s: the repo %q is not in the route", t.Key, t.Repo)
			}
			return fmt.Errorf("task %s: the repo %q is not in any route", t.Key, t.Repo)
		}
		if !slices.Contains(repos, t.Repo) {
			repos = append(repos, t.Repo)
		}
	}
	return fmt.Errorf("no single route has all repos of the tasks: %s", strings.Join(repos, ", "))
}

// keepsOrder refuses a task that waits for one in a repo that the route merges later.
func keepsOrder(tasks []Task, byKey map[string]Task, r config.Route) error {
	order := r.To.Order
	if len(order) == 0 {
		order = r.To.Repos
	}
	for _, t := range tasks {
		if !slices.Contains(order, t.Repo) {
			return fmt.Errorf("its order does not list the repo %s", t.Repo)
		}
	}
	for _, t := range tasks {
		for _, k := range t.After {
			if first := byKey[k].Repo; slices.Index(order, first) > slices.Index(order, t.Repo) {
				return fmt.Errorf("task %s in %s waits for %s in %s, but the route has %s before %s", t.Key, t.Repo, k, first, t.Repo, first)
			}
		}
	}
	return nil
}
