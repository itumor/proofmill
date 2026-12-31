package router

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/packs"
)

// scenario is a file that a person wrote to judge every change. The writer does not get it, or it could
// fit its change to it.
type scenario struct {
	path string
	mode fs.FileMode // 0: the base has no regular file with this name, so there is nothing to hide
}

const (
	noScenario = "a hidden scenario"
	hiddenNote = "Hidden scenarios judge this change too: scripts of a person that say what the program must do. " +
		"Their files are left out of this folder on purpose, and leaving them out is no part of your change. " +
		"Do not look for them, and make no file in their place. Do what the ticket asks for, in every case and not only in those that you can test."
)

// scenarios reads the list of a commit, as the checks do. It is empty while the setting is off.
func (j *job) scenarios(ctx context.Context, clone, commit string) ([]scenario, error) {
	f := j.cfg.FeatureOf("tests", j.route) // as the checks see it: a dark project always runs its scenarios
	if on, _ := f.Settings["scenarios"].(bool); !on || !f.On {
		return nil, nil
	}
	const file = ".proofmill/checks.yaml"
	broken := func(err error) error {
		return fmt.Errorf("refused: the list of scenarios in %s cannot be read, so they cannot be hidden from the writer: %w", file, err)
	}
	name := commit + ":" + file
	raw, err := patch.Git(ctx, clone, nil, []byte(name+"\n"), "cat-file", "--batch", "--follow-symlinks")
	if err != nil {
		return nil, broken(err)
	}
	head, text, _ := bytes.Cut(raw, []byte("\n"))
	if string(head) == name+" missing" {
		return nil, nil
	}
	about := strings.Fields(string(head)) // id, type and size; a link that leads nowhere has another form
	if len(about) != 3 || about[1] != "blob" {
		return nil, broken(errors.New("it is no file of the repo"))
	}
	size, err := strconv.Atoi(about[2])
	if err != nil || size > len(text) {
		return nil, broken(fmt.Errorf("git answers %q", head))
	}
	p, err := packs.Parse(text[:size], nil)
	if err != nil {
		return nil, broken(err)
	}
	if len(p.Scenarios) == 0 {
		return nil, nil
	}
	list, err := patch.Git(ctx, clone, nil, nil, append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", commit, "--"}, p.Scenarios...)...)
	if err != nil {
		return nil, broken(err)
	}
	modes := map[string]fs.FileMode{}
	for _, line := range strings.Split(string(list), "\x00") {
		switch about, file, _ := strings.Cut(line, "\t"); {
		case strings.HasPrefix(about, "100755 "):
			modes[file] = 0o755
		case strings.HasPrefix(about, "100"):
			modes[file] = 0o644
		}
	}
	var out []scenario
	for _, f := range p.Scenarios {
		out = append(out, scenario{f, modes[f]})
	}
	return out, nil
}

// conceal takes the scenarios out of a folder that the writer gets.
func (u *unit) conceal(dir string) error {
	if len(u.hidden) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, s := range u.hidden {
		if s.mode == 0 {
			continue
		}
		if ok, err := folders(root, path.Dir(s.path), false); err != nil {
			return err
		} else if !ok {
			continue
		}
		if err := root.RemoveAll(s.path); err != nil {
			return err
		}
		for d := path.Dir(s.path); d != "." && root.Remove(d) == nil; d = path.Dir(d) { // a folder can say what was in it
		}
	}
	return nil
}

// reveal puts each scenario that is not there back into the answer of the writer, as a checkout of the
// base would, so that the patch does not delete it. What the writer made in its place stays, and the
// change is refused for it.
func (u *unit) reveal(ctx context.Context, dir string) error {
	if len(u.hidden) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	env := []string{"GIT_DIR=" + filepath.Join(u.clone, ".git"), "GIT_WORK_TREE=" + dir} // as in patch.Diff
	for _, s := range u.hidden {
		if s.mode == 0 {
			continue
		}
		if ok, err := folders(root, path.Dir(s.path), true); err != nil {
			return err
		} else if !ok {
			continue
		}
		if _, err := root.Lstat(s.path); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		text, err := patch.Git(ctx, dir, env, nil, "cat-file", "--filters", "HEAD:"+s.path)
		if err != nil {
			return err
		}
		if err := root.WriteFile(s.path, text, s.mode); err != nil {
			return err
		}
	}
	return nil
}

// folders reports whether dir and everything above it are real folders. A link of the writer could lead
// to another place of the repo. With create, those that are missing are made.
func folders(root *os.Root, dir string, create bool) (bool, error) {
	if dir == "." {
		return true, nil
	}
	if ok, err := folders(root, path.Dir(dir), create); !ok || err != nil {
		return false, err
	}
	info, err := root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && create:
		return true, root.Mkdir(dir, 0o755)
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return info.IsDir(), nil
}

// covered makes a text of the factory fit for the writer: it says that there are hidden scenarios, and
// does not name one. An empty text stays empty.
func (u *unit) covered(text string) string {
	if len(u.hidden) == 0 || text == "" {
		return text
	}
	return strings.TrimRight(u.nameless(text), "\n") + "\n\n" + hiddenNote + "\n"
}

// guided is the guide for the writer of u.
func (u *unit) guided(guide string) string {
	if len(u.hidden) == 0 {
		return guide
	}
	return u.covered(guide + "\n## Hidden scenarios")
}

func (u *unit) nameless(text string) string {
	var names []string
	for _, s := range u.hidden {
		quoted := strconv.Quote(s.path)
		names = append(names, s.path, quoted[1:len(quoted)-1], strings.ReplaceAll(s.path, "'", `'\''`), octal(s.path))
	}
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) }) // one can be the begin of another
	for _, n := range slices.Compact(names) {
		text = replaceWhole(text, n, noScenario)
	}
	return text
}

// octal is how git writes a name with other letters than those of ASCII.
func octal(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		switch {
		case c >= utf8.RuneSelf:
			fmt.Fprintf(&b, `\%03o`, c)
		case c == '"':
			b.WriteString(`\"`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// replaceWhole replaces a name where it is not a part of a longer word, or a scenario with the name
// "run" would spoil every text.
func replaceWhole(text, name, with string) string {
	part := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	var b strings.Builder
	for last := rune(0); ; {
		i := strings.Index(text, name)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		if i > 0 {
			last, _ = utf8.DecodeLastRuneInString(text[:i])
		}
		next, _ := utf8.DecodeRuneInString(text[i+len(name):])
		b.WriteString(text[:i])
		if part(last) || part(next) {
			b.WriteString(name)
		} else {
			b.WriteString(with)
		}
		last, _ = utf8.DecodeLastRuneInString(name)
		text = text[i+len(name):]
	}
}
