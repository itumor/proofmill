// Package upgrades lists the Go modules that a repo requires, and those with a newer version. It starts
// no job, writes no file and runs nothing from the repo, whose text is only data here.
package upgrades

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/itumor/proofmill/factory/command"
)

// maxFile is the size above which a go.mod is refused instead of read.
const maxFile = 8 << 20

func init() {
	command.All["upgrades"] = command.Command{NoConfig: true, Run: run,
		Help: "list what each go.mod below this folder requires; --latest asks the module proxy for newer versions, --json prints them for detect; starts nothing"}
}

// require is one require line of a go.mod.
type require struct {
	file, path, version string
	indirect, replaced  bool

	newer string // the newest version, when it is above version and of the same major version
	major string // "PATH VERSION" of the newest major version
	note  string // why no version is known
}

func (r require) line() string {
	out := Name(r.file) + "  " + r.path + "  " + r.version
	if r.indirect {
		out += "  indirect"
	}
	if r.replaced {
		out += "  not upgradable"
	}
	if r.newer != "" {
		out += "  newer: " + r.newer
	}
	if r.major != "" {
		out += "  new major version, for a person: " + r.major
	}
	if r.note != "" {
		out += "  " + r.note
	}
	return out
}

func run(ctx context.Context, _ command.Env, args []string) error {
	fs := flag.NewFlagSet("upgrades", flag.ContinueOnError)
	latest := fs.Bool("latest", false, "ask the module proxy of Go for newer versions; it sees the names of the modules")
	asJSON := fs.Bool("json", false, "with --latest: print the upgrades within a major version as findings for detect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := command.None(fs.Args()); err != nil {
		return err
	}
	if *asJSON && !*latest {
		return errors.New("--json needs --latest, because without it no newer version is known")
	}
	list, failed := read(".")
	if *latest {
		p, err := findProxy(ctx)
		if err != nil {
			return err
		}
		failed = errors.Join(failed, p.fill(ctx, list))
	}
	return errors.Join(show(os.Stdout, list, *asJSON), failed)
}

func show(w io.Writer, list []require, asJSON bool) error {
	if asJSON {
		b, err := json.MarshalIndent(findings(list), "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\n", b)
		return err
	}
	for _, r := range list {
		if _, err := fmt.Fprintln(w, r.line()); err != nil {
			return err
		}
	}
	return nil
}

// Finding is one entry of the file that proofmill detect reads.
type Finding struct {
	Source string `json:"source"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// findings leaves out new major versions: they change the code that uses them, so a person starts them.
func findings(list []require) []Finding {
	out := []Finding{} // detect refuses null
	for _, r := range list {
		if r.newer == "" {
			continue
		}
		out = append(out, Finding{
			Source: "upgrades",
			Title:  fmt.Sprintf("Upgrade %s from %s to %s in %s", r.path, r.version, r.newer, Name(r.file)),
			// No backticks: features.clarify stops a ticket when a term in them stands in no file.
			Body: fmt.Sprintf("%s requires %s %s, and the module proxy has %s. Change only this requirement and what it needs in go.mod and go.sum. The commands are: go get %s@%s, and then: go mod tidy.",
				Name(r.file), r.path, r.version, r.newer, r.path, r.newer) +
				"\n\nThe build and all tests of the module have to pass with the new version. When one fails because of it, repair the code that uses the module, and weaken no test.",
		})
	}
	return out
}

// read returns the require lines of every go.mod below dir. A file that cannot be read does not hide the others.
func read(dir string) ([]require, error) {
	files, failed := Files(dir)
	var list []require
	for _, f := range files {
		some, err := requires(f.Name, f.Text)
		failed = errors.Join(failed, err)
		list = append(list, some...)
	}
	return list, failed
}

// requires does not use modfile.ParseLax, which leaves out replace.
// ponytail: a replace in go.work is not read; add it when a repo uses one.
func requires(name string, text []byte) ([]require, error) {
	f, err := modfile.Parse(Name(name), text, nil)
	if err != nil {
		return nil, errors.New(Plain(err.Error()))
	}
	var out []require
	var failed error
	for _, r := range f.Require {
		if module.CheckImportPath(r.Mod.Path) != nil { // the parser takes any text, also one that looks like a line of ours
			failed = errors.Join(failed, fmt.Errorf("%s requires %q, which is no path of a module", Name(name), r.Mod.Path))
			continue
		}
		out = append(out, require{file: name, path: r.Mod.Path, version: r.Mod.Version, indirect: r.Indirect,
			replaced: slices.ContainsFunc(f.Replace, func(x *modfile.Replace) bool { return x.Old.Path == r.Mod.Path })})
	}
	return out, failed
}

// File is a go.mod, with its name below the folder that was searched.
type File struct {
	Name string
	Text []byte
}

// Files returns every go.mod below dir, except in the folders that Go leaves out too and in node_modules.
// It follows no link, so nothing outside dir is read. The files are valid also when the error is not nil: it
// names what could not be read. No go.mod at all is an error, because an empty list would look like a good answer.
func Files(dir string) ([]File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []File
	var failed []error
	fail := func(err error) error { // and goes on
		failed = append(failed, errors.New(Plain(err.Error())))
		return nil
	}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil && d == nil {
			return err
		}
		if err != nil {
			return fail(err)
		}
		base := path.Base(name)
		if d.IsDir() {
			if name != "." && (base[0] == '.' || base[0] == '_' || slices.Contains([]string{"vendor", "testdata", "node_modules"}, base)) {
				return fs.SkipDir
			}
			return nil
		}
		if base != "go.mod" {
			return nil
		}
		if !d.Type().IsRegular() {
			return fail(fmt.Errorf("%s is a link or no file, and was not read", Name(name)))
		}
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return fail(err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
		if err == nil && len(b) > maxFile {
			err = fmt.Errorf("%s is larger than %d bytes", Name(name), maxFile)
		}
		if err != nil {
			return fail(err)
		}
		out = append(out, File{name, b})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 && len(failed) == 0 {
		return nil, fmt.Errorf("there is no go.mod in %s or below it", dir)
	}
	slices.SortFunc(out, func(a, b File) int { return cmp.Compare(a.Name, b.Name) })
	return out, errors.Join(failed...)
}

var harmless = regexp.MustCompile(`^[\w./@+~-]+$`)

// Name quotes the name of a file that could pose as other text.
func Name(s string) string {
	if harmless.MatchString(s) {
		return s
	}
	return strconv.Quote(strings.ReplaceAll(s, "`", "'"))
}

// Plain keeps text of a repo from starting a line of its own or steering the terminal.
func Plain(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}
