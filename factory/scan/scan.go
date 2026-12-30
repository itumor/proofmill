// Package scan runs the vet step of the Go pack over a whole repo, and not only over one change. The repo
// is untrusted: only that one command runs, and what it prints is data. Nothing here changes a file of the
// repo or starts a job.
package scan

import (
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
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/upgrades"
)

// longest ends a scan that hangs.
const longest = 15 * time.Minute

func init() {
	command.All["scan"] = command.Command{NoConfig: true, Run: run,
		Help: "DIR: run go vet over every Go module in DIR and print each finding; --json prints them for detect; changes no code"}
}

type finding struct{ file, line, text string }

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
	mods, err := upgrades.Files(dir)
	if err != nil {
		return err
	}
	goTool, err := tool(ctx)
	if err != nil {
		return err
	}
	var found []finding
	var failed []string
	checked := 0
	for _, m := range mods {
		sub := path.Dir(m.Name)
		out, err := vet(ctx, goTool, filepath.Join(dir, filepath.FromSlash(sub)))
		if ctx.Err() != nil {
			return fmt.Errorf("failed: the scan was ended before it was complete: %w", ctx.Err())
		}
		if err == nil {
			checked++
			continue
		}
		if empty.MatchString(out) {
			continue
		}
		some, rest := parse(sub, out)
		if found = append(found, some...); len(some) == 0 && len(rest) == 0 {
			rest = []string{err.Error()}
		}
		if len(rest) > 0 {
			failed = append(failed, fmt.Sprintf("failed: go vet did not check all of %s:\n  %s", upgrades.Plain(m.Name), strings.Join(rest, "\n  ")))
		}
	}
	if err := show(w, found, asJSON); err != nil {
		return err
	}
	var problems []error
	if len(found) > 0 {
		problems = append(problems, fmt.Errorf("go vet findings: %d", len(found)))
	}
	if len(failed) > 0 {
		problems = append(problems, errors.New(strings.Join(failed, "\n")))
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	if checked == 0 {
		return errors.New("failed: no module here has a Go package for this system, so nothing was checked")
	}
	if !asJSON {
		_, err = fmt.Fprintf(w, "clean, modules checked: %d\n", checked)
	}
	return err
}

func show(w io.Writer, found []finding, asJSON bool) error {
	if !asJSON {
		for _, f := range found {
			if _, err := fmt.Fprintf(w, "%s:%s: %s\n", f.file, f.line, f.text); err != nil {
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
				Body: "`go vet ./...` has to pass for this file, and the behaviour stays the same.\n"})
		}
		out[i].Body += "\n- line " + f.line + ": " + f.text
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

// vet is the vet step of packs/go/each.sh. It downloads nothing, and starts no C compiler and no git. The
// workspace is off, because go writes its go.work.sum.
func vet(ctx context.Context, goTool, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, goTool, "vet", "./...")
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

var (
	empty = regexp.MustCompile(`(?m)^no packages to vet$`)
	place = regexp.MustCompile(`^(?:vet: )?(.+?):(\d+)(?::\d+)?: (.+)$`)
	// unloaded is an import that Go cannot find here. Then it checks nothing, which says nothing about the code.
	unloaded = regexp.MustCompile(`module lookup disabled|no required module provides|missing go\.sum entry|cannot find module|inconsistent vendoring|updates to go\.mod needed|is not in std`)
)

// parse splits what go vet printed in the folder sub into findings, and lines that say why it could not
// check something. A place outside the repo is no finding: a //line comment can name any file.
func parse(sub, out string) (found []finding, rest []string) {
	for l := range strings.Lines(out) {
		l = strings.TrimRight(l, "\r\n")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "\t") { // a package, or more about the line before
			continue
		}
		m := place.FindStringSubmatch(l)
		if m == nil || unloaded.MatchString(l) || !filepath.IsLocal(m[1]) || path.Base(m[1]) == "go.mod" {
			rest = append(rest, upgrades.Plain(l))
			continue
		}
		found = append(found, finding{upgrades.Plain(path.Join(sub, filepath.ToSlash(m[1]))), m[2], upgrades.Plain(m[3])})
	}
	return found, rest
}
