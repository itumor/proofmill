package cli

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/results"
)

// This file looks at the numbers of migration files for doctor. It reads names of files and nothing else: it
// opens no migration, writes nothing and knows no database.

// patience is how long doctor looks for migration folders. Somebody may call it in a very large folder.
const patience = 5 * time.Second

// manyLines is how many lines about migrations doctor prints.
const manyLines = 20

var (
	// number is what a migration file begins with: 0001_init.sql, 1-init.sql, 0001.up.sql, V1__init.sql. A version
	// can have more parts, such as V1_1__init.sql and 1.1_init.sql.
	number = regexp.MustCompile(`^(?:[Vv](\d+)((?:[._]\d+)*)__|(\d+)((?:\.\d+)*)[_.-])`)
	// dated is a file that begins with a date and more: 2026_12_30_101500_users.php, 20261230_01_users.sql.
	dated = regexp.MustCompile(`^(\d{4}[_.-]\d{2}[_.-]\d{2}|(19|20)\d{6}[_-]\d)`)
	// squashed is a file of Django that stands for several numbers.
	squashed = regexp.MustCompile(`^\d+_squashed_(\d+)`)
	// migrates is an ending of a file that a tool runs. Notes and snapshots beside it have no order.
	migrates = regexp.MustCompile(`(?i)\.(sql|py|rb|php|js|ts|go|java|kt|cs|xml|ya?ml)$`)
	// direction is the word for one half of a migration that has two files.
	direction = regexp.MustCompile(`(?i)(^|[_-])(up|down)$`)
)

// foreign are folders with the work of others or with copies of the own work.
var foreign = []string{"node_modules", "vendor", "site-packages", "testdata", "target", "build", "dist"}

// migrationLines names each gap and each duplicate in the numbers of the migration folders below root. Without
// one it says nothing. It does not look into data, where the jobs keep their files.
func migrationLines(ctx context.Context, root, data string) (lines []string) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	data, _ = filepath.Abs(data)
	unread := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(root, path)
		ours := slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(s string) bool { return s == "migrations" || s == "migrate" })
		if err != nil {
			if ours {
				unread++
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		full, _ := filepath.Abs(path)
		if path != root && (strings.HasPrefix(d.Name(), ".") || slices.Contains(foreign, d.Name()) || full == data) {
			return filepath.SkipDir
		}
		if !ours {
			return nil
		}
		files, err := os.ReadDir(path)
		if err != nil {
			return nil // the walk meets the same error and counts it
		}
		var names []string
		for _, f := range files {
			if !f.IsDir() {
				names = append(names, f.Name())
			}
		}
		for _, line := range misnumbered(names) {
			lines = append(lines, results.Plain(line+" in "+filepath.ToSlash(rel)))
		}
		return nil
	})
	if more := len(lines) - manyLines; more > 0 {
		lines = append(lines[:manyLines], fmt.Sprintf("migrations: %d more lines are not shown", more))
	}
	if err != nil {
		lines = append(lines, fmt.Sprintf("migrations: not every folder was looked at within %v", patience))
	}
	if unread > 0 {
		lines = append(lines, fmt.Sprintf("migrations: %d migration folders could not be read", unread))
	}
	return lines
}

// misnumbered returns what is wrong with the numbers of the files of one folder, in their order. A folder may
// begin with any number, because old migrations are often put together into one.
func misnumbered(files []string) (lines []string) {
	type step struct {
		n, last uint64   // last is higher than n for a file that stands for several numbers
		text    string   // the number as it is written
		parts   string   // what a version has behind it, such as .1
		names   []string // what follows the number, without direction and ending
		files   []string // the first file of each name
	}
	var steps []*step
	for _, file := range files {
		m := number.FindStringSubmatch(file)
		if m == nil || dated.MatchString(file) || !migrates.MatchString(file) || strings.HasSuffix(file, "_test.go") {
			continue
		}
		text := cmp.Or(m[1], m[3])
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			continue // too long to be a number that somebody counts
		}
		parts := strings.ReplaceAll(m[2]+m[4], "_", ".")
		i := slices.IndexFunc(steps, func(s *step) bool { return s.n == n && s.parts == parts })
		if i < 0 {
			i, steps = len(steps), append(steps, &step{n: n, last: n, text: text, parts: parts})
		}
		s := steps[i]
		if q := squashed.FindStringSubmatch(file); q != nil { // it may stand beside the files that it replaces
			if last, err := strconv.ParseUint(q[1], 10, 64); err == nil {
				s.last = max(s.last, last)
			}
			continue
		}
		name, _, _ := strings.Cut(file[len(m[0]):], ".")
		if name = direction.ReplaceAllString(name, ""); !slices.Contains(s.names, name) {
			s.names, s.files = append(s.names, name), append(s.files, file)
		}
	}
	slices.SortFunc(steps, func(a, b *step) int { return cmp.Or(cmp.Compare(a.n, b.n), cmp.Compare(a.parts, b.parts)) })
	seen := uint64(0) // the highest number so far
	for i, s := range steps {
		// Six digits and more without a zero in front are a date or a time, and there every number has a gap before it.
		counts := len(s.text) < 6 || s.text[0] == '0'
		if i > 0 && counts && s.n > seen+1 {
			width := 0
			for _, text := range []string{steps[i-1].text, s.text} {
				if text[0] == '0' {
					width = max(width, len(text))
				}
			}
			what := fmt.Sprintf("%0*d is missing", width, seen+1)
			if s.n > seen+2 {
				what = fmt.Sprintf("%0*d to %0*d are missing", width, seen+1, width, s.n-1)
			}
			lines = append(lines, "migration gap: "+what)
		}
		seen = max(seen, s.last)
		if len(s.names) > 1 {
			lines = append(lines, fmt.Sprintf("migration duplicate: %s is used by %s", s.text+s.parts, strings.Join(s.files, ", ")))
		}
	}
	return lines
}
