// Package scan runs the vet step of the Go pack over a whole repo, and not only over one change. The repo
// is untrusted: only that one command runs, and what it prints is data. Nothing here changes a file of the
// repo or starts a job.
package scan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/upgrades"
)

// longest ends a scan that hangs.
const longest = 15 * time.Minute

func init() {
	command.All["scan"] = command.Command{NoConfig: true, Run: run,
		Help: "DIR: run go vet over every Go module in DIR and print each finding; --json prints them for detect; changes no code"}
}

type finding struct {
	file string
	line int
	text string
}

func run(ctx context.Context, _ command.Env, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the findings for detect, one for each file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: scan [--json] DIR")
	}
	ctx, stop := context.WithTimeout(ctx, longest)
	defer stop()
	return scan(ctx, os.Stdout, fs.Arg(0), *asJSON)
}

func scan(ctx context.Context, w io.Writer, dir string, asJSON bool) error {
	dir, err := filepath.Abs(dir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir) // go prints some places with the whole real path
	}
	if err != nil {
		return err
	}
	mods, unread := upgrades.Files(dir)
	if len(mods) == 0 {
		return unread
	}
	goTool, err := tool(ctx)
	if err != nil {
		return err
	}
	var found []finding
	var ignored []string
	var problems []error
	if unread != nil {
		problems = append(problems, fmt.Errorf("failed: %w", unread))
	}
	for _, m := range mods {
		if f, err := modfile.Parse(m.Name, m.Text, nil); err == nil { // go says what is wrong with it otherwise
			for _, i := range f.Ignore {
				ignored = append(ignored, upgrades.Name(i.Path)+" by "+upgrades.Name(m.Name))
			}
		}
		sub := filepath.FromSlash(path.Dir(m.Name))
		out, err := vet(ctx, goTool, filepath.Join(dir, sub))
		if ctx.Err() != nil {
			problems = append(problems, fmt.Errorf("failed: the scan was ended before it was complete: %w", ctx.Err()))
			break
		}
		some, rest := parse(dir, sub, out)
		found = append(found, some...)
		if err != nil && len(rest) == 0 { // findings alone are no error with -json
			rest = []string{err.Error()}
		}
		if len(rest) > 0 {
			problems = append(problems, fmt.Errorf("failed: go vet did not check all of %s:\n  %s", upgrades.Name(m.Name), strings.Join(rest, "\n  ")))
		}
	}
	if err := show(w, found, asJSON); err != nil {
		return err
	}
	if len(found) > 0 {
		problems = append([]error{fmt.Errorf("go vet findings: %d", len(found))}, problems...)
	}
	for _, i := range ignored {
		fmt.Fprintln(os.Stderr, "left out: "+i) // not into the JSON
	}
	if !asJSON && len(problems) == 0 {
		_, err = fmt.Fprintf(w, "clean, modules checked: %d\n", len(mods))
		return err
	}
	return errors.Join(problems...)
}

func show(w io.Writer, found []finding, asJSON bool) error {
	if !asJSON {
		for _, f := range found {
			if _, err := fmt.Fprintf(w, "%s:%d: %s\n", f.file, f.line, f.text); err != nil {
				return err
			}
		}
		return nil
	}
	b, err := json.MarshalIndent(drafts(found), "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}

// drafts makes one entry for each file. The title has no line and no number of findings, so that a later
// scan gives the same ticket.
func drafts(found []finding) []upgrades.Finding {
	out := []upgrades.Finding{} // detect refuses null
	for _, f := range found {
		title := "Repair what go vet finds in " + f.file
		i := slices.IndexFunc(out, func(d upgrades.Finding) bool { return d.Title == title })
		if i < 0 {
			i = len(out)
			out = append(out, upgrades.Finding{Source: "scan", Title: title,
				Body: "The command go vet ./... has to pass for this file, and the behaviour stays the same.\n"})
		}
		// No backticks: features.clarify stops a ticket when a term in them stands in no file.
		out[i].Body += fmt.Sprintf("\n- line %d: %s", f.line, strings.ReplaceAll(f.text, "`", "'"))
	}
	return out
}

// tool returns the go program itself. The one in PATH can belong to a version manager such as asdf, which
// reads a file of the current folder and may start a program that the repo names. So it is asked at the
// root folder, and never started in the repo.
func tool(ctx context.Context) (string, error) {
	bin, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("scan needs Go on this machine: %w", err)
	}
	cmd := exec.CommandContext(ctx, bin, "env", "GOROOT")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	root := strings.TrimSpace(string(out))
	if err != nil || !filepath.IsAbs(root) {
		return "", fmt.Errorf("cannot find the go program: go env GOROOT gave %q, %v", root, err)
	}
	return filepath.Join(root, "bin", "go"), nil
}

// kept are the variables that go vet gets from this machine, for its caches. No secret is among them.
var kept = []string{"PATH", "HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "GOPATH", "GOCACHE", "GOMODCACHE"}

// vet is the vet step of packs/go/each.sh, with JSON as its output. It downloads nothing, and starts no C compiler and no git. The
// workspace is off, because go writes its go.work.sum.
func vet(ctx context.Context, goTool, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, goTool, "vet", "-json", "./...")
	cmd.Dir = dir
	cmd.Env = []string{"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-buildvcs=false", "CGO_ENABLED=0", "GOWORK=off"}
	for _, k := range kept {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so that the end of the time also stops its children
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// place is where go vet found something: the file, the line and mostly the column.
var place = regexp.MustCompile(`(?s)^(.+?):(\d+)(?::\d+)?$`)

// parse splits what go vet -json printed in the folder sub of dir into findings, and lines that say why it
// could not check something. A finding is JSON, and everything else is plain text: code that does not
// compile, also because it needs cgo, a missing library or a broken go.mod. A place outside the repo is no
// finding either: a //line comment can name any file.
func parse(dir, sub, out string) (found []finding, rest []string) {
	block := ""
	for l := range strings.Lines(out) {
		l = strings.TrimRight(l, "\r\n")
		switch {
		case block != "" || l == "{":
			if block += l + "\n"; l != "}" {
				continue
			}
			some, bad := diagnostics(dir, sub, block)
			found, rest, block = append(found, some...), append(rest, bad...), ""
		case l != "{}" && strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "#"): // # is the name of a package
			rest = append(rest, upgrades.Plain(l))
		}
	}
	if block != "" {
		rest = append(rest, "the output of go vet ends too early")
	}
	slices.SortFunc(found, func(a, b finding) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.text, b.text))
	})
	return slices.Compact(found), rest // a file can be in a package and in the one of its tests
}

// diagnostics reads one JSON object of go vet: package, analyzer, and its findings or an error.
func diagnostics(dir, sub, block string) (found []finding, rest []string) {
	var packages map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(block), &packages); err != nil {
		return nil, []string{"the output of go vet cannot be read: " + upgrades.Plain(err.Error())}
	}
	for name, analyzers := range packages {
		for analyzer, raw := range analyzers {
			var list []struct{ Posn, Message string }
			if json.Unmarshal(raw, &list) != nil {
				rest = append(rest, upgrades.Plain(name+": "+analyzer+": "+string(raw)))
				continue
			}
			for _, d := range list {
				file, line, ok := within(dir, sub, d.Posn)
				if !ok {
					rest = append(rest, upgrades.Plain(d.Posn+": "+d.Message))
					continue
				}
				found = append(found, finding{upgrades.Name(file), line, upgrades.Plain(d.Message)})
			}
		}
	}
	slices.Sort(rest)
	return found, rest
}

// within returns the file of a place, below dir, and its line.
func within(dir, sub, posn string) (string, int, bool) {
	m := place.FindStringSubmatch(posn)
	if m == nil {
		return "", 0, false
	}
	file := m[1]
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, sub, file)
	}
	file, err := filepath.Rel(dir, file)
	line, err2 := strconv.Atoi(m[2])
	return filepath.ToSlash(file), line, err == nil && err2 == nil && filepath.IsLocal(file)
}
