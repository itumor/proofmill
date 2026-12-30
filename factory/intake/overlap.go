package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

func init() {
	command.All["overlap"] = command.Command{Help: "list ticket files that look alike by title or plan files; only reads, and closes nothing", Run: overlap}
}

// alike is the score that a pair must exceed: more than half of all title words, or of all plan files,
// of the two tickets are the same.
const alike = 0.5

// fillers are words that say nothing about what a ticket wants.
var fillers = []string{"a", "an", "and", "as", "at", "by", "for", "from", "in", "is", "of", "on", "or", "the", "to", "with"}

// compared is what counts of one ticket. Its text is data: nothing here reaches a route or a plan.
type compared struct {
	key, file string
	words     map[string]bool
	files     map[planFile]bool
}

type planFile struct{ repo, path string }

// overlap compares the tickets of all connections of type file. It only reads the ticket folders.
func overlap(_ context.Context, e command.Env, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	return listOverlap(os.Stdout, e.Config)
}

func listOverlap(w io.Writer, c *config.Config) error {
	var tickets []compared
	var refused []string
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(c.Connections)) {
		conn := c.Connections[name]
		if conn.Type != "file" {
			continue
		}
		dir := ticketFolder(c, conn)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		found, bad, err := readFolder(c, conn)
		if err != nil {
			return err
		}
		tickets, refused = append(tickets, found...), append(refused, bad...)
	}
	if len(seen) == 0 { // an empty list would look like a valid answer
		return errors.New("overlap reads ticket files, and the config has no connection of type file")
	}
	lines := pairs(tickets)
	if len(lines) == 0 {
		lines = []string{fmt.Sprintf("no overlap found, tickets compared: %d", len(tickets))}
	}
	for _, line := range append(lines, refused...) {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

func ticketFolder(c *config.Config, conn config.Connection) string {
	if filepath.IsAbs(conn.Path) {
		return filepath.Clean(conn.Path)
	}
	return filepath.Join(c.Dir, conn.Path)
}

// readFolder reads the ticket files of one folder, and returns a line for each one that it refuses.
func readFolder(c *config.Config, conn config.Connection) (tickets []compared, refused []string, err error) {
	dir := ticketFolder(c, conn)
	list, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) { // no tickets yet, or a wrong path
		fmt.Fprintf(os.Stderr, "the ticket folder %s does not exist\n", dir)
	} else if err != nil {
		return nil, nil, fmt.Errorf("cannot read the ticket folder: %w", err)
	}
	keys := map[string]bool{}
	for _, entry := range list {
		if ext := filepath.Ext(entry.Name()); ext != ".yaml" && ext != ".json" || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		t, err := readTicket(filepath.Join(dir, entry.Name()))
		if err == nil && t.Schedule != nil {
			dated := t // next puts a date into the key, and people know the ticket by the key in the file
			_, err = dated.next(filepath.Join(dir, entry.Name()))
		}
		if err == nil && keys[t.Key] {
			err = fmt.Errorf("ticket %s exists twice", t.Key)
		}
		file := filepath.Join(conn.Path, entry.Name())
		var one compared
		if err == nil {
			one, err = t.compared(file, firstRepo(c, dir, t.Labels))
		}
		if err != nil {
			refused = append(refused, plain(fmt.Sprintf("%s refused, not compared: %v", file, err)))
			continue
		}
		keys[t.Key] = true
		tickets = append(tickets, one)
	}
	return tickets, refused, nil
}

// firstRepo is the repo that the short form "files" of a plan means: the first one of the route that
// takes the ticket. A ticket without the labels of any route may get them later, so then the first route
// of the folder counts.
func firstRepo(c *config.Config, dir string, labels []string) string {
	first := ""
	for _, r := range c.Routes {
		conn := c.Tracker(r)
		if conn.Type != "file" || ticketFolder(c, conn) != dir || len(r.To.Repos) == 0 {
			continue
		}
		if !slices.ContainsFunc(r.From.Labels, func(l string) bool { return !slices.Contains(labels, l) }) {
			return r.To.Repos[0]
		}
		first = cmp.Or(first, r.To.Repos[0])
	}
	return first
}

func (t ticketFile) compared(file, repo string) (compared, error) {
	out := compared{key: t.Key, file: file, words: map[string]bool{}, files: map[planFile]bool{}}
	written, err := planInText(t.Body)
	if err != nil {
		return out, err
	}
	if t.Plan != nil && written != nil {
		return out, errors.New("the ticket has more than one plan")
	}
	p, err := cmp.Or(t.Plan, written).plan([]string{repo})
	if err != nil {
		return out, err
	}
	if p != nil {
		for _, change := range p.Changes {
			for _, f := range change.Files {
				out.files[planFile{strings.ToLower(change.Repo), path.Clean(f)}] = true
			}
		}
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(t.Title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}) {
		if !slices.Contains(fillers, word) {
			out.words[word] = true
		}
	}
	return out, nil
}

// pairs returns a line for each pair that looks alike, the highest score first.
func pairs(tickets []compared) []string {
	type pair struct {
		score float64
		line  string
	}
	var found []pair
	// Two folders may use the same key, and only then a line needs the file too.
	used := map[string]int{}
	for _, t := range tickets {
		used[t.key]++
	}
	name := func(t compared) string {
		if used[t.key] > 1 {
			return t.key + " (" + t.file + ")"
		}
		return t.key
	}
	tickets = slices.SortedFunc(slices.Values(tickets), func(a, b compared) int {
		return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(a.file, b.file))
	})
	for i, a := range tickets {
		for _, b := range tickets[i+1:] {
			words, byTitle := common(a.words, b.words)
			files, byFiles := common(a.files, b.files)
			score := max(byTitle, byFiles)
			if score <= alike {
				continue
			}
			line := fmt.Sprintf("%s %s  score %.2f", name(a), name(b), score)
			if len(words) > 0 {
				slices.Sort(words)
				line += "  words: " + strings.Join(words, ", ")
			}
			if len(files) > 0 {
				var paths []string
				for _, f := range files {
					paths = append(paths, f.path)
				}
				slices.Sort(paths)
				line += "  files: " + strings.Join(slices.Compact(paths), ", ")
			}
			found = append(found, pair{score, plain(line)})
		}
	}
	slices.SortStableFunc(found, func(a, b pair) int { return cmp.Compare(b.score, a.score) })
	var lines []string
	for _, p := range found {
		lines = append(lines, p.line)
	}
	return lines
}

// common returns what is in both sets, and its share of all that is in either of them.
func common[T comparable](a, b map[T]bool) (both []T, share float64) {
	for x := range a {
		if b[x] {
			both = append(both, x)
		}
	}
	if len(both) == 0 {
		return nil, 0
	}
	return both, float64(len(both)) / float64(len(a)+len(b)-len(both))
}

// plain keeps the text of a ticket from starting a line of its own or steering the terminal.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}
