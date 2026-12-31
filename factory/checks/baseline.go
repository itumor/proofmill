package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

const baselineName = "baseline test"

// Count runs the test commands of the packs on the last commit. The checks of the repo itself are left out:
// whoever wrote them knows what they count.
func (r tests) Count(ctx context.Context, in ports.CheckIn) (out []ports.Counted, err error) {
	c, err := read(ctx, in.Clone)
	if err != nil {
		return nil, err
	}
	dir, remove, err := scratch.Dir("proofmill-count-")
	if err != nil {
		return nil, err
	}
	defer remove()
	base, err := c.export(ctx, dir, "base", c.base)
	if err != nil {
		return nil, err
	}
	for _, p := range r.packs {
		if len(p.When) > 0 && !c.has(p.When) {
			continue
		}
		for _, k := range p.Tests {
			if k.Passed == "" {
				continue
			}
			run := func() (outcome, error) {
				return r.run(ctx, in, base, shell{image: k.Image, run: k.Run, passed: k.Passed, pack: p.FS})
			}
			o, err := run()
			if err == nil {
				o, err = second(o, run)
			}
			if err != nil {
				return nil, err
			}
			one := ports.Counted{Pack: p.Name, Test: k.Name, Exit: o.exit, Passed: o.passed}
			if len(k.Files) > 0 { // else it counts something other than tests, such as valid folders
				one.Files = slices.Clone(p.Restore)
			}
			out = append(out, one)
		}
	}
	return out, nil
}

// sure judges the first test of a project: the change adds only new files, they bring a test that passes, and
// that test notices when the rest of the repo is broken. so is the evidence of the test commands.
func (r tests) sure(ctx context.Context, in ports.CheckIn, c *change, dir string, list []packs.Pack, patterns []string, so []contract.Evidence) (contract.Evidence, error) {
	for _, f := range c.files {
		if c.base[f] != "" {
			return failed(baselineName, "this request only adds new test files, and the change touches %q", f), nil
		}
	}
	files := c.restored(patterns, true)
	tree, err := c.export(ctx, dir, "baseline", files)
	if err != nil {
		return contract.Evidence{}, err
	}
	said, err := spoil(tree, files, patterns)
	if err != nil {
		return contract.Evidence{}, err
	}
	ran, unclear, log := 0, 0, ""
	for _, p := range list {
		for _, k := range p.Tests {
			name := p.Name + ": " + k.Name + " with the new tests"
			if k.Passed == "" || !slices.ContainsFunc(so, func(e contract.Evidence) bool { return e.Name == name && e.Result == "passed" }) {
				continue
			}
			if ran++; len(said) == 0 {
				unclear++
				continue
			}
			run := func() (outcome, error) {
				return r.run(ctx, in, tree, shell{image: k.Image, run: k.Run, passed: k.Passed, pack: p.FS})
			}
			o, err := run()
			if err == nil {
				o, err = second(o, run)
			}
			if err != nil {
				return contract.Evidence{}, err
			}
			switch log = o.log; {
			case o.exit == 0:
				e := failed(baselineName, "the new test cannot fail: %s still passes when the rest of the repo is broken. Check a result that the repo really gives, compare it with the right one, and get it inside the test, because what runs before the tests stays whole", k.Name)
				e.Log = clean("What was broken, all at once:\n" + strings.Join(said[:min(len(said), 20)], "\n"))
				return e, nil
			case o.exit == killed || !testFailed(o.failed):
				unclear++
			}
		}
	}
	switch {
	case ran == 0:
		return failed(baselineName, "the new files bring no test that passes, so the next change would find none either"), nil
	case len(said) == 0:
		return contract.Evidence{Name: baselineName, Result: "skipped", Summary: "the repo holds nothing that could be broken to try the new test, so a person has to see whether it can fail"}, nil
	case unclear > 0:
		return contract.Evidence{Name: baselineName, Result: "skipped", Summary: "with the rest of the repo broken, the tests did not come as far as the new one, so a person has to see whether it can fail", Log: log}, nil
	}
	return contract.Evidence{Name: baselineName, Result: "passed", Summary: "the new test fails when the rest of the repo is broken"}, nil
}

// unbegun are lines about a file or a package that ended before its tests: go could not build it, node or
// pytest could not load it, or unittest made a test of its own out of that. An empty test ends there too.
var unbegun = regexp.MustCompile(`\[(build|setup) failed\]|^\s*not ok \d+ - .*\.[cm]?[jt]s$|^ERROR [^:]+\.py( |$)|unittest\.loader\._FailedTest`)

// testFailed reports whether one of the lines that name failed tests is about a test that ran.
func testFailed(lines string) bool {
	return slices.ContainsFunc(strings.Split(lines, "\n"), func(l string) bool {
		return strings.TrimSpace(l) != "" && !unbegun.MatchString(l)
	})
}

// others are files that no test of the repo is about, and without which nothing starts.
var others = []string{"vendor/", "node_modules/", "go.sum", "go.work", "go.work.sum"}

// spoil breaks every file in tree that is no test and no setting of a test tool, and says what it did. A test
// must still be able to start, or its failure would say nothing. So Go code still builds, and the files that
// describe a project stay readable. Everything else becomes nonsense.
func spoil(tree string, files listing, patterns []string) (said []string, err error) {
	root, err := os.OpenRoot(tree) // no symbolic link of the repo leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	text := map[string][]byte{}
	for f, line := range files {
		if !strings.HasPrefix(line, "100") || packs.Match(f, others) { // a link or a submodule
			continue
		}
		if text[f], err = root.ReadFile(f); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(text))
	for f := range text {
		if !fromBase(f, patterns) {
			names = append(names, f)
		}
	}
	slices.Sort(names)
	for i, f := range names {
		out, did := []byte(nonsense), []string{"nonsense"}
		switch name := path.Base(f); {
		case strings.HasSuffix(name, ".go"):
			out, did = spoilGo(text[f], fmt.Sprintf("brokenToTry%d", i))
		case name == "go.mod":
			out, did = spoilModule(f, text)
		case name == "package.json":
			out, did = spoilPackage(text[f]), []string{"another name and nothing else"}
		case name == "pyproject.toml" || name == "setup.cfg":
			out, did = nil, []string{"empty"}
		}
		if len(did) == 0 || string(out) == string(text[f]) {
			continue
		}
		if err := root.WriteFile(f, out, 0o600); err != nil {
			return nil, err
		}
		for _, d := range did {
			said = append(said, fmt.Sprintf("%q: %s", f, d))
		}
	}
	return said, nil
}

// brokenNow says inside spoiled Go code whether to break it now. What runs before the first test, such as the
// value of a variable of a package, init and TestMain, has to stay whole: else the program ends before any test
// starts, and that says nothing about the test.
const brokenNow = `
func %[1]s() bool {
	pcs := make([]uintptr, 1024)
	frames := %[1]sRuntime.CallersFrames(pcs[:%[1]sRuntime.Callers(1, pcs)])
	for {
		f, more := frames.Next()
		if f.Function == "testing.(*M).Run" {
			return true
		}
		if len(f.Function) >= 14 && f.Function[:14] == "runtime.doInit" || len(f.Function) >= 9 && f.Function[len(f.Function)-9:] == ".TestMain" {
			return false
		}
		if !more {
			return true
		}
	}
}
`

// spoilGo turns every condition in a function around, while a test runs. A function without one panics. The
// condition of a loop stays, because the loop might never end. Code that cannot be read stays as it is. name is
// for what the code needs in addition, and must be another one for each file of a package.
func spoilGo(src []byte, name string) (out []byte, said []string) {
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, "", src, parser.SkipObjectResolution)
	if err != nil {
		return src, nil
	}
	at := func(p token.Pos) int { return set.File(f.FileStart).Offset(p) }
	line := func(p token.Pos) int { return set.File(f.FileStart).PositionFor(p, false).Line }
	type edit struct {
		at   int
		text string
	}
	var edits []edit // in the order of the text
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv == nil && fn.Name.Name == "init" {
			continue
		}
		before := len(edits)
		var turn func(ast.Node) bool
		turn = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ForStmt:
				for _, part := range []ast.Node{n.Init, n.Post, n.Body} {
					if part != nil {
						ast.Inspect(part, turn)
					}
				}
				return false
			case *ast.GenDecl:
				return n.Tok != token.CONST // it must stay a constant
			case *ast.BinaryExpr:
				if _, ok := flips[n.Op]; !ok {
					return true
				}
				from, to := at(n.Pos()), at(n.End())
				edits = append(edits, edit{from, "(("}, edit{to, ") != " + name + "())"})
				text := strings.Join(strings.Fields(string(src[from:to])), " ")
				said = append(said, fmt.Sprintf("line %d: %s -> !(%s)", line(n.OpPos), text, text))
				return false // turned twice, a part of it would be right again
			}
			return true
		}
		ast.Inspect(fn.Body, turn)
		if len(edits) == before {
			edits = append(edits, edit{at(fn.Body.Lbrace) + 1, " if " + name + `() { panic("broken to try the test") };`})
			said = append(said, fmt.Sprintf("line %d: %s panics", line(fn.Pos()), fn.Name.Name))
		}
	}
	if len(edits) == 0 {
		return src, nil
	}
	edits = append([]edit{{at(f.Name.End()), "; import " + name + `Runtime "runtime"`}}, edits...)
	last := 0
	for _, e := range edits {
		out = append(append(out, src[last:e.at]...), e.text...)
		last = e.at
	}
	out = append(out, src[last:]...)
	return fmt.Appendf(out, "\n"+brokenNow, name), said
}

var moduleLine = regexp.MustCompile(`(?m)^module[ \t]+"?([^\s"]+)"?`)

// spoilModule gives a module another name, unless code or another module uses the right one.
func spoilModule(file string, all map[string][]byte) (out []byte, said []string) {
	m := moduleLine.FindSubmatch(all[file])
	if m == nil {
		return all[file], nil
	}
	name := string(m[1])
	for f, text := range all {
		if strings.HasSuffix(f, ".go") && imports(text, name) || f != file && path.Base(f) == "go.mod" && strings.Contains(string(text), name) {
			return all[file], nil
		}
	}
	return moduleLine.ReplaceAll(all[file], []byte("module broken.invalid/module")), []string{"another name of the module"}
}

// imports reports whether Go code uses a package of a module, or cannot be read.
func imports(src []byte, module string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	return err != nil || slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool {
		p := strings.Trim(i.Path.Value, "`\"")
		return p == module || strings.HasPrefix(p, module+"/")
	})
}

// spoilPackage keeps only how node reads the files of a package.
func spoilPackage(src []byte) []byte {
	var was struct {
		Type string `json:"type,omitempty"`
	}
	if json.Unmarshal(src, &was) != nil {
		return src
	}
	out, _ := json.Marshal(map[string]string{"name": "broken-to-try-the-test", "type": was.Type})
	if was.Type == "" {
		out = []byte(`{"name":"broken-to-try-the-test"}`)
	}
	return out
}
