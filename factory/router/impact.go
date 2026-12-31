package router

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/patch"
)

const (
	impactTime  = 2 * time.Minute // for one scan; it is information, so a request does not wait longer
	impactFile  = 8 << 20         // a larger source file is not read
	impactBatch = 16 << 20        // how much source is in memory at once
	impactText  = 4000            // bytes of names in a request, whose text has a limit on every forge
)

// withoutImpact returns the features without the switch for the line, without the breaker and without the
// switch side_by_side. They change no result, so they make no new work out of a finished ticket.
func withoutImpact(features map[string]config.Feature) map[string]config.Feature {
	features = withoutSide(withoutBreaker(features))
	f, ok := features["request"]
	if _, set := f.Settings["impact"]; !ok || !set {
		return features
	}
	f.Settings = maps.Clone(f.Settings)
	delete(f.Settings, "impact")
	features = maps.Clone(features)
	features["request"] = f
	return features
}

// withoutBreaker returns the features without the thresholds that stop the whole factory. They change
// no result of a job, so they make no new work out of a finished ticket.
func withoutBreaker(features map[string]config.Feature) map[string]config.Feature {
	if _, set := features["breaker"]; !set {
		return features
	}
	features = maps.Clone(features)
	if delete(features, "breaker"); len(features) == 0 {
		return nil // the same as a file without features
	}
	return features
}

const sideBySide = "side_by_side" // the setting of the scheduler

// withoutSide returns the features without the switch that lets projects work at the same time. A block of the
// scheduler that somebody wrote only for it goes away too.
func withoutSide(features map[string]config.Feature) map[string]config.Feature {
	f, ok := features["scheduler"]
	if _, set := f.Settings[sideBySide]; !ok || !set {
		return features
	}
	f.Settings = maps.Clone(f.Settings)
	delete(f.Settings, sideBySide)
	features = maps.Clone(features)
	if features["scheduler"] = f; plainScheduler(f) {
		delete(features, "scheduler")
	}
	if len(features) == 0 {
		return nil // the same as a file without features
	}
	return features
}

// plainScheduler reports whether the block says only that the scheduler is on, as it is without the block.
func plainScheduler(f config.Feature) bool { return f.On && len(f.Settings) == 1 }

// schedulerTwin returns features that mean the same as these and have another print: with a plain block of the
// scheduler, or without it. Whoever puts side_by_side into such a block, or takes it out again, may have finished
// tickets from the time before under the other print. ok is false when a block says more.
func schedulerTwin(features map[string]config.Feature) (twin map[string]config.Feature, ok bool) {
	f, there := features["scheduler"]
	if there && !plainScheduler(f) {
		return nil, false
	}
	twin = maps.Clone(features)
	if there {
		if delete(twin, "scheduler"); len(twin) == 0 {
			twin = nil
		}
		return twin, true
	}
	if twin == nil {
		twin = map[string]config.Feature{}
	}
	twin["scheduler"] = config.Feature{On: true, Settings: map[string]any{"on": true}}
	return twin, true
}

// impact is the line that says which packages of the repo import a changed Go package. It reads the
// stored copy of the unit, which a run after a restart has too. It never fails: what the scan cannot
// tell is unknown.
func (j *job) impact(ctx context.Context, dir string, u boxUnit) string {
	ctx, stop := context.WithTimeout(ctx, impactTime)
	defer stop()
	names, all, err := importers(ctx, filepath.Join(dir, u.Git), cmp.Or(u.From, "HEAD"), u.Commit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "the impact of %s in %s is not known completely: %v\n", j.ticket.Key, u.Repo, err)
	}
	return impactLine(names, all && err == nil)
}

// impactLine shows names from the repo as code on one line, so that none of them becomes active. all
// is false when a part of the change has an unknown reach.
func impactLine(names []string, all bool) string {
	var parts []string
	size := 0
	for i, n := range names {
		n = "`" + strings.ReplaceAll(Inert(oneLine(Visible(n))), "`", "'") + "`"
		if size += len(n); size > impactText {
			parts = append(parts, fmt.Sprintf("%d more", len(names)-i))
			break
		}
		parts = append(parts, n)
	}
	if !all {
		parts = append(parts, "unknown")
	} else if len(parts) == 0 {
		parts = append(parts, "no importer found")
	}
	return "Impact: " + strings.Join(parts, ", ") + " (may be incomplete)"
}

// source is a Go file or a go.mod of a commit.
type source struct {
	name, id string
	size     int
}

// importers returns the packages at commit that import a package with a changed Go file. all is false
// when a changed file belongs to no Go package that it knows. With an error the list holds what was
// found until then.
func importers(ctx context.Context, git, from, commit string) (names []string, all bool, err error) {
	env := []string{"GIT_DIR=" + git}
	changed, err := patch.Git(ctx, git, env, nil, "diff-tree", "-r", "-z", "--name-only", "--no-renames", from, commit, "--")
	if err != nil {
		return nil, false, err
	}
	tree, err := patch.Git(ctx, git, env, nil, "ls-tree", "-r", "-l", "-z", "--full-tree", commit)
	if err != nil {
		return nil, false, err
	}
	var code, mods []source
	var skipped error
	for entry := range strings.SplitSeq(string(tree), "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		f := strings.Fields(meta) // mode, type, id, size
		if len(f) != 4 || !strings.HasPrefix(f[0], "100") {
			continue // a link or another repo
		}
		mod := path.Base(name) == "go.mod"
		if !mod && !isGo(name) {
			continue
		}
		size, err := strconv.Atoi(f[3])
		if err != nil {
			return nil, false, fmt.Errorf("size of %q: %w", name, err)
		}
		switch s := (source{name, f[2], size}); {
		case size > impactFile:
			skipped = fmt.Errorf("%q is too large to read", name)
		case mod:
			mods = append(mods, s)
		default:
			code = append(code, s)
		}
	}

	modules := map[string]string{} // folder to module path
	if err := read(ctx, git, mods, func(name string, text []byte) {
		modules[path.Dir(name)] = modulePath(string(text))
	}); err != nil {
		return nil, false, err
	}
	all = true
	touched := map[string]bool{}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(changed), "\x00"), "\x00") {
		if p := importPath(modules, path.Dir(name)); isGo(name) && p != "" {
			touched[p] = true
		} else {
			all = false
		}
	}
	if len(touched) == 0 {
		return nil, all, skipped
	}

	found := map[string]bool{}
	err = read(ctx, git, code, func(name string, text []byte) {
		file, err := parser.ParseFile(token.NewFileSet(), "", text, parser.ImportsOnly)
		if err != nil {
			skipped = fmt.Errorf("%q: %w", name, err)
		}
		if file == nil {
			return
		}
		dir := path.Dir(name)
		me := importPath(modules, dir)
		for _, i := range file.Imports {
			// A test beside a package may import it. That is no other package.
			if p, err := strconv.Unquote(i.Path.Value); err == nil && touched[p] && p != me {
				found[cmp.Or(me, dir)] = true // code outside a module has only its folder
			}
		}
	})
	return slices.Sorted(maps.Keys(found)), all, errors.Join(err, skipped)
}

// isGo reports whether the go command takes the file as a part of a package.
func isGo(name string) bool {
	if !strings.HasSuffix(name, ".go") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(name, "/"), func(s string) bool {
		return s == "testdata" || strings.HasPrefix(s, "_") || strings.HasPrefix(s, ".")
	})
}

// importPath is how other packages name the one in dir, or empty when no module holds it.
func importPath(modules map[string]string, dir string) string {
	if i := strings.LastIndex("/"+dir, "/vendor/"); i >= 0 {
		return dir[i+len("vendor/"):]
	}
	for top := dir; ; top = path.Dir(top) {
		if m, ok := modules[top]; ok {
			if m == "" || top == dir {
				return m
			}
			return m + "/" + strings.TrimPrefix(dir, strings.TrimPrefix(top+"/", "./"))
		}
		if top == "." {
			return ""
		}
	}
}

// modulePath finds the name of the module in a go.mod, or nothing.
func modulePath(text string) string {
	for line := range strings.Lines(text) {
		line, _, _ = strings.Cut(line, "//")
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			if p, err := strconv.Unquote(f[1]); err == nil {
				return p
			}
			return f[1]
		}
	}
	return ""
}

// read hands over the text of each file, a batch at a time.
func read(ctx context.Context, git string, files []source, use func(name string, text []byte)) error {
	for len(files) > 0 {
		n, size := 0, 0
		var ids bytes.Buffer
		for n < len(files) && (n == 0 || size+files[n].size <= impactBatch) {
			size += files[n].size
			ids.WriteString(files[n].id + "\n")
			n++
		}
		out, err := patch.Git(ctx, git, []string{"GIT_DIR=" + git}, ids.Bytes(), "cat-file", "--batch")
		if err != nil {
			return err
		}
		for _, f := range files[:n] {
			head, rest, _ := bytes.Cut(out, []byte("\n"))
			if string(head) != fmt.Sprintf("%s blob %d", f.id, f.size) || len(rest) <= f.size {
				return fmt.Errorf("git gave no text of %q", f.name)
			}
			use(f.name, rest[:f.size])
			out = rest[f.size+1:]
		}
		files = files[n:]
	}
	return nil
}
