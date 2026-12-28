package checks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/sortie-ai/sortie/factory/patch"
	"github.com/sortie-ai/sortie/packs"
)

// runDir is where a check finds its pack, the change and the place for its output.
const runDir = ".proofmill-run"

// own is the folder with the repo's own checks. It always comes from the base.
var own = []string{"/.proofmill/"}

// usualTests are test files that every repo is likely to have, for repos without a pack.
var usualTests = []string{"*_test.*", "test_*.*", "*.test.*", "*.spec.*", "test.sh", "tests.sh", "test/", "tests/", "__tests__/", "spec/", "testdata/", "conftest.py"}

// listing maps each path of a git tree to its line in the form that git update-index reads.
type listing map[string]string

func git(ctx context.Context, clone string, env []string, stdin []byte, args ...string) ([]byte, error) {
	return patch.Git(ctx, clone, env, stdin, args...)
}

func list(ctx context.Context, clone, tree string) (listing, error) {
	out, err := git(ctx, clone, nil, nil, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	l := listing{}
	for _, line := range bytes.Split(out, []byte{0}) {
		if _, name, ok := bytes.Cut(line, []byte("\t")); ok {
			l[string(name)] = string(line)
		}
	}
	return l, nil
}

// change is the base and the patched state of a repo as git sees them. The clone stays as it is.
type change struct {
	clone     string
	baseID    string
	base, now listing
	files     []string // changed paths
}

func read(ctx context.Context, clone string) (*change, error) {
	id, err := git(ctx, clone, nil, nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return nil, err
	}
	staged, err := git(ctx, clone, nil, nil, "write-tree")
	if err != nil {
		return nil, err
	}
	c := &change{clone: clone, baseID: strings.TrimSpace(string(id))}
	if c.base, err = list(ctx, clone, c.baseID); err != nil {
		return nil, err
	}
	if c.now, err = list(ctx, clone, strings.TrimSpace(string(staged))); err != nil {
		return nil, err
	}
	for f, line := range c.now {
		if c.base[f] != line {
			c.files = append(c.files, f)
		}
	}
	for f := range c.base {
		if _, ok := c.now[f]; !ok {
			c.files = append(c.files, f)
		}
	}
	slices.Sort(c.files)
	return c, nil
}

// trick finds names that would let one file take the place of another one on some file systems.
func (c *change) trick() string {
	seen := map[string]string{}
	for f := range c.now {
		key := strings.ToLower(norm.NFC.String(f))
		if strings.HasPrefix(key, runDir) {
			return f
		}
		if other, ok := seen[key]; ok && (c.base[f] == "" || c.base[other] == "") {
			return f
		}
		seen[key] = f
	}
	return ""
}

// has reports whether the base or the change has a matching file, so that removing it switches nothing off.
func (c *change) has(patterns []string) bool {
	for _, l := range []listing{c.base, c.now} {
		for f := range l {
			if packs.Match(f, patterns) {
				return true
			}
		}
	}
	return false
}

// restored is the patched state in which matching files are those of the base. New matching files
// stay only if keepNew is set.
func (c *change) restored(patterns []string, keepNew bool) listing {
	out := listing{}
	for f, line := range c.now {
		if !packs.Match(f, patterns) || (keepNew && c.base[f] == "") {
			out[f] = line
		}
	}
	for f, line := range c.base {
		if packs.Match(f, patterns) {
			out[f] = line
		}
	}
	return out
}

// touched splits the changed files that match into those that the base has and new ones.
func (c *change) touched(patterns []string) (edited, added []string) {
	for _, f := range c.files {
		if !packs.Match(f, patterns) {
			continue
		}
		if c.base[f] != "" {
			edited = append(edited, f)
		} else {
			added = append(added, f)
		}
	}
	return
}

// export writes a listing to a new folder below dir.
func (c *change) export(ctx context.Context, dir, name string, l listing) (string, error) {
	to := filepath.Join(dir, name)
	if err := os.Mkdir(to, 0o700); err != nil || len(l) == 0 {
		return to, err
	}
	var in bytes.Buffer
	for _, line := range l {
		in.WriteString(line)
		in.WriteByte(0)
	}
	env := []string{"GIT_INDEX_FILE=" + to + ".index"}
	if _, err := git(ctx, c.clone, env, in.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return to, err
	}
	_, err := git(ctx, c.clone, env, nil, "checkout-index", "--all", "--prefix="+to+"/")
	return to, err
}

// addedLines returns the new lines of a patch without the marks of git.
func addedLines(p []byte) []byte {
	var out bytes.Buffer
	for _, l := range bytes.SplitAfter(p, []byte("\n")) {
		if bytes.HasPrefix(l, []byte("+")) && !bytes.HasPrefix(l, []byte("+++ b/")) {
			out.Write(l[1:])
		}
	}
	return out.Bytes()
}
