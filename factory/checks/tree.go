package checks

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/sortie-ai/sortie/factory/patch"
	"github.com/sortie-ai/sortie/factory/plan/risk"
	"github.com/sortie-ai/sortie/packs"
)

// runDir is where a check finds its pack, the change and the place for its output.
const runDir = ".proofmill-run"

// own is the folder with the repo's own checks. It always comes from the base.
var own = []string{"/.proofmill/"}

// usualTests are test files that every repo is likely to have, for repos without a pack.
var usualTests = []string{"*_test.*", "test_*.*", "*.test.*", "*.spec.[jt]s", "*.spec.[jt]sx", "*.spec.[cm][jt]s", "*_spec.rb", "test.sh", "tests.sh", "test/", "tests/", "__tests__/", "testdata/", "conftest.py"}

// environment matches settings of an environment that has the name "test", such as
// envs/test/main.tf, inventories/test/hosts.yml and values.test.yaml. They are no tests.
var environment = regexp.MustCompile(`(^|/)(envs?|environments?|inventor(y|ies)|overlays|clusters|stages?)/(.*/)?tests?/(.*/)?([^./][^/]*\.(ya?ml|json|ini|cfg|conf|properties|toml|j2)|hosts)$|\.(tf|tofu|tfvars)(\.json)?$|(^|/)values\.tests?\.ya?ml$`)

// fromBase reports whether a file comes from the base when the patterns name it.
func fromBase(file string, patterns []string) bool {
	return packs.Match(file, own) || packs.Match(file, patterns) && !environment.MatchString(file)
}

// emptyFile is the content of every empty file, so it does not show that one was moved.
const emptyFile = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"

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
	diff      []byte   // from textDiff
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
	c.diff, err = textDiff(ctx, clone)
	return c, err
}

// textDiff is the change as text, also where git or an attribute of the repo says "binary".
// The patch of the worker would hide such a file from everything that reads it.
func textDiff(ctx context.Context, clone string) ([]byte, error) {
	return git(ctx, clone, nil, nil, "diff", "--cached", "--text", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD")
}

// trick finds names that would let one file take the place of another one on some file systems.
func (c *change) trick() string {
	seen := map[string]string{}
	for f := range c.now {
		key := strings.ToLower(norm.NFC.String(f))
		if strings.Contains("/"+key, "/"+runDir) {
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
// stay only if keepNew is set and they are not a copy of a file that was moved, because the
// original is back. A file of the base also wins against a folder with its name and against a file
// with the name of its folder.
func (c *change) restored(patterns []string, keepNew bool) listing {
	out, back, moved := listing{}, map[string]bool{}, map[string]bool{}
	content := func(line string) string { id, _, _ := strings.Cut(line, "\t"); return id }
	for f, line := range c.base {
		if fromBase(f, patterns) {
			back[f] = true
			if c.now[f] == "" && !strings.Contains(line, " "+emptyFile+"\t") {
				moved[content(line)] = true
			}
		}
	}
	for f, line := range c.now {
		if fromBase(f, patterns) && (!keepNew || c.base[f] != "" || moved[content(line)]) {
			continue
		}
		covered := false
		for d := path.Dir(f); d != "."; d = path.Dir(d) {
			covered = covered || back[d]
		}
		if !covered {
			out[f] = line
		}
	}
	for f := range back {
		out[f] = c.base[f]
		for d := path.Dir(f); d != "."; d = path.Dir(d) {
			delete(out, d)
		}
	}
	return out
}

// moved maps the old name of each file that has only a new name to that name.
func (c *change) moved() map[string]string {
	at, out := map[string]string{}, map[string]string{}
	for _, f := range c.files {
		if id, _, _ := strings.Cut(c.now[f], "\t"); c.base[f] == "" {
			at[id] = f
		}
	}
	for _, f := range c.files {
		if id, _, _ := strings.Cut(c.base[f], "\t"); id != "" && c.now[f] == "" && at[id] != "" {
			out[f] = at[id]
		}
	}
	return out
}

// touched splits the changed files that match into those that the base has and new ones.
func (c *change) touched(patterns []string) (edited, added []string) {
	for _, f := range c.files {
		if !fromBase(f, patterns) {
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
	// A .gitattributes of the change must not rewrite the files of the base: another line end or
	// encoding would break a check, and a check that was broken before proves nothing. So the
	// attributes come from an empty tree. git before 2.41 does not know the option and stops here.
	none, err := git(ctx, c.clone, nil, nil, "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return to, err
	}
	_, err = git(ctx, c.clone, env, nil, "--attr-source="+strings.TrimSpace(string(none)), "checkout-index", "--all", "--prefix="+to+"/")
	return to, err
}

// addedLines returns the new lines of a patch without the marks of git.
func addedLines(p []byte) []byte {
	var out bytes.Buffer
	risk.Lines(p, func(_ string, mark byte, line string) {
		if mark == '+' {
			out.WriteString(line + "\n")
		}
	})
	return out.Bytes()
}
