package checks

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

const (
	mostListed  = 50               // how many mutants the command lists
	mostPlanted = 8                // how many of them a job tries
	plantTime   = 10 * time.Minute // how long a job tries them, all together
	plantedName = "planted mistakes"
)

func init() {
	command.All["mutants"] = command.Command{Help: "--patch FILE [--run CMD] [--image IMAGE]: list small mistakes that could be planted into the added lines of Go files, and say which of them CMD notices", Run: mutantsCommand}
}

// flips are the planted mistakes. Each one keeps the types, so the code still compiles. That is why no
// sum is flipped: a plus also joins texts, and a minus does not.
var flips = map[token.Token]token.Token{
	token.LSS: token.GEQ, token.GEQ: token.LSS, token.GTR: token.LEQ, token.LEQ: token.GTR,
	token.EQL: token.NEQ, token.NEQ: token.EQL, token.LAND: token.LOR, token.LOR: token.LAND,
}

// mutant is one flipped operator in an added line.
type mutant struct {
	file     string
	line     int
	at       int // where the operator starts in the text that was read
	was, is  token.Token
	from, to string // the expression before and after
}

func (m mutant) String() string { return fmt.Sprintf("%s:%d: %s -> %s", m.file, m.line, m.from, m.to) }

// plant returns src with the mistake in it.
func (m mutant) plant(src []byte) []byte {
	return slices.Concat(src[:m.at], []byte(m.is.String()), src[m.at+len(m.was.String()):])
}

// piece is a hunk of a patch as it is after the change.
type piece struct {
	file  string
	first int // the line in the file at which it begins
	text  []byte
	added map[int]bool // lines in the file
}

var hunkHead = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// pieces reads the hunks of the Go files in a patch from git. Tests are left out, and so is what no
// build of the repo contains. A name with a line break could put a line of its own into the evidence.
func pieces(patch []byte) (out []piece) {
	number := func(s string) int {
		if s == "" {
			return 1 // git leaves it out
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0 // no file has so many lines
		}
		return n
	}
	file, minus, plus, line := "", 0, 0, 0
	for l := range strings.SplitSeq(string(patch), "\n") {
		if minus <= 0 && plus <= 0 { // inside a hunk no line is a header
			if strings.HasPrefix(l, "diff --git ") {
				file = ""
			} else if name, ok := strings.CutPrefix(l, "+++ "); ok {
				file, _ = strings.CutPrefix(unquote(strings.TrimSuffix(name, "\t")), "b/")
			} else if h := hunkHead.FindStringSubmatch(l); h != nil {
				minus, line, plus = number(h[1]), number(h[2]), number(h[3])
				out = append(out, piece{file: file, first: line, added: map[int]bool{}})
			}
			continue
		}
		if l == "" || l[0] == '\\' {
			continue
		}
		if l[0] == '-' || l[0] == ' ' {
			minus--
		}
		if l[0] == '+' || l[0] == ' ' {
			p := &out[len(out)-1]
			p.text = append(append(p.text, l[1:]...), '\n')
			if l[0] == '+' {
				p.added[line] = true
			}
			plus--
			line++
		}
	}
	return slices.DeleteFunc(out, func(p piece) bool {
		return !strings.HasSuffix(p.file, ".go") || strings.ContainsFunc(p.file, unicode.IsControl) || strings.HasSuffix(p.file, "_test.go") ||
			slices.ContainsFunc(strings.Split(p.file, "/"), func(d string) bool {
				return d == "testdata" || d == "vendor" || strings.HasPrefix(d, "_") || strings.HasPrefix(d, ".")
			})
	})
}

// mutants finds the operators in the added lines of p, in the order of the text. It reads tokens, so an
// operator in a text or a comment is none. ponytail: a hunk that begins inside a text or a comment of
// several lines is read wrongly; a job and --run read the whole file.
func mutants(p piece) (out []mutant) {
	type tok struct {
		at, end int
		kind    token.Token
	}
	f := token.NewFileSet().AddFile("", -1, len(p.text))
	var s scanner.Scanner
	s.Init(f, p.text, func(token.Position, string) {}, 0)
	var all []tok
	for {
		pos, kind, lit := s.Scan()
		if kind == token.EOF {
			break
		}
		if lit == "" || kind == token.SEMICOLON {
			lit = kind.String()
		}
		at := f.Offset(pos)
		all = append(all, tok{at, min(at+len(lit), len(p.text)), kind})
	}
	// ends reports whether a token ends the operand of op.
	ends := func(op, t token.Token) bool {
		switch t {
		case token.COMMA, token.SEMICOLON, token.COLON, token.ASSIGN, token.DEFINE, token.LBRACE, token.RBRACE:
			return true
		case token.LAND, token.LOR:
			return op != token.LAND && op != token.LOR
		}
		return t.IsKeyword() || t >= token.ADD_ASSIGN && t <= token.AND_NOT_ASSIGN
	}
	// reach goes from the operator i to the end of its operand in the direction by.
	reach := func(i, by int) int {
		opens, closes := []token.Token{token.LPAREN, token.LBRACK}, []token.Token{token.RPAREN, token.RBRACK}
		if by < 0 {
			opens, closes = closes, opens
		}
		deep, j := 0, i+by
		for ; j >= 0 && j < len(all); j += by {
			k := all[j].kind
			if slices.Contains(opens, k) {
				deep++
			} else if slices.Contains(closes, k) {
				deep--
			}
			if deep < 0 || deep == 0 && ends(all[i].kind, k) {
				break
			}
		}
		return j - by
	}
	for i, t := range all {
		line := p.first + f.PositionFor(f.Pos(t.at), false).Line - 1
		is, ok := flips[t.kind]
		if !ok || !p.added[line] {
			continue
		}
		left, right := string(p.text[all[reach(i, -1)].at:t.at]), string(p.text[t.end:all[reach(i, 1)].end])
		one := func(op token.Token) string { return strings.Join(strings.Fields(left+op.String()+right), " ") }
		out = append(out, mutant{file: p.file, line: line, at: t.at, was: t.kind, is: is, from: one(t.kind), to: one(is)})
	}
	return out
}

// whole finds the mutants of a patch in the files of tree, which has the patch in it.
func whole(tree string, patch []byte) (out []mutant, err error) {
	root, err := os.OpenRoot(tree) // no symbolic link of the repo leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []piece
	for _, p := range pieces(patch) {
		if n := len(files); n > 0 && files[n-1].file == p.file {
			for l := range p.added {
				files[n-1].added[l] = true
			}
			continue
		}
		if info, err := root.Lstat(p.file); err != nil {
			return nil, err
		} else if !info.Mode().IsRegular() {
			continue // a link, which has no code of its own
		}
		if p.text, err = root.ReadFile(p.file); err != nil {
			return nil, err
		}
		p.first = 1
		files = append(files, p)
	}
	for _, p := range files {
		out = append(out, mutants(p)...)
	}
	return out, nil
}

// spread takes n of a list, evenly over all of it, and always the same ones.
func spread(list []mutant, n int) []mutant {
	if len(list) <= n {
		return list
	}
	out := make([]mutant, n)
	for i := range out {
		out[i] = list[i*len(list)/n]
	}
	return out
}

// What happened to a mutant.
const (
	noticed  = "killed"
	survived = "survived"
	unclear  = "unclear"
	untried  = "not tried"
)

// unbuilt matches what go build, go vet and go test print about code that does not build. A command that
// fails for that reason has tested nothing.
const unbuilt = `\[(build|setup) failed\]|^(vet: )?[^ :]+\.go:[0-9]+:[0-9]+: `

// try plants each mutant into tree, one at a time, and runs the commands until one of them fails. Only a
// command that ran to its end and failed has noticed the mistake: one that was killed or did not build has
// not. When the time is over, the rest is not tried. The tree is afterwards as it was.
func (r *runner) try(ctx context.Context, in ports.CheckIn, tree string, list []mutant, commands []shell, limit time.Duration) ([]string, error) {
	fates := slices.Repeat([]string{untried}, len(list))
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	short, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	one := func(m mutant) (string, error) {
		src, err := root.ReadFile(m.file)
		if err != nil {
			return "", err
		}
		if err := root.WriteFile(m.file, m.plant(src), 0o600); err != nil {
			return "", err
		}
		fate := survived
		for _, c := range commands {
			c.passed = unbuilt
			o, err := r.run(short, in, tree, c)
			if err != nil {
				return "", errors.Join(err, root.WriteFile(m.file, src, 0o600))
			}
			if o.exit == killed {
				fate = unclear // another command may still notice it
			} else if o.exit != 0 {
				if fate = noticed; o.passed > 0 {
					fate = unclear // and no other command can build it either
				}
				break
			}
		}
		return fate, root.WriteFile(m.file, src, 0o600)
	}
	for i, m := range list {
		fate, err := one(m)
		if short.Err() != nil && ctx.Err() == nil {
			return fates, nil
		}
		if err != nil {
			return nil, err
		}
		fates[i] = fate
	}
	return fates, nil
}

// tally counts the fates for a summary.
func tally(fates []string) string {
	var out []string
	for _, f := range []string{noticed, survived, unclear, untried} {
		n := 0
		for _, x := range fates {
			if x == f {
				n++
			}
		}
		out = append(out, fmt.Sprintf("%d %s", n, f))
	}
	return strings.Join(out, ", ")
}

// planted tries some mistakes against the checks of the plan that passed. The result is never "failed",
// and it is "passed" only when a mistake was noticed and none survived. A change without a place for a
// mistake gets no evidence.
func (r tests) planted(ctx context.Context, in ports.CheckIn, c *change, tree string, patterns []string, commands []shell) ([]contract.Evidence, error) {
	list, err := whole(tree, c.diff)
	if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(m mutant) bool { return fromBase(m.file, patterns) })
	if len(list) == 0 || len(commands) == 0 {
		return nil, nil
	}
	some := spread(list, mostPlanted)
	fates, err := r.try(ctx, in, tree, some, commands, plantTime)
	if err != nil {
		return nil, err
	}
	e := contract.Evidence{Name: plantedName, Result: "skipped", Summary: fmt.Sprintf("%s, of %d places in the added lines", tally(fates), len(list))}
	if slices.Contains(fates, noticed) && !slices.Contains(fates, survived) {
		e.Result = "passed"
	} else if slices.Contains(fates, survived) {
		e.Summary += "; the checks of the plan do not notice each mistake that survived"
	}
	var log strings.Builder
	for i, m := range some {
		fmt.Fprintf(&log, "%s: %s\n", m, fates[i])
	}
	e.Log = clean(log.String())
	return []contract.Evidence{e}, nil
}

// survivors gives the lines about mistakes that survived, for the reviewer.
func survivors(before []contract.Evidence) string {
	var out strings.Builder
	for _, e := range before {
		if e.Name != plantedName {
			continue
		}
		for l := range strings.Lines(e.Log) {
			if strings.HasSuffix(strings.TrimSpace(l), ": "+survived) {
				out.WriteString(strings.TrimSpace(l) + "\n")
			}
		}
	}
	return out.String()
}

func mutantsCommand(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("mutants", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the error says it
	file, run, image := fs.String("patch", "", ""), fs.String("run", "", ""), fs.String("image", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" || fs.NArg() > 0 {
		return errors.New("usage: mutants --patch FILE [--run CMD] [--image IMAGE]")
	}
	patch, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(patch)) > 0 && !bytes.Contains(patch, []byte("@@ ")) && !bytes.Contains(patch, []byte("diff --git ")) {
		return fmt.Errorf("%s is no patch from git", *file)
	}
	var list []mutant
	tree := ""
	var r *runner
	var in ports.CheckIn
	if *run == "" {
		for _, p := range pieces(patch) {
			list = append(list, mutants(p)...)
		}
	} else {
		if r, in, err = byHand(ctx, e, *image); err != nil {
			return err
		}
		dir, err := os.MkdirTemp("", "proofmill-mutants-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if tree, err = patchedTree(ctx, in.Clone, dir, patch); err != nil {
			return err
		}
		if list, err = whole(tree, patch); err != nil {
			return err
		}
	}
	if len(list) == 0 {
		fmt.Println("no mutants")
		return nil
	}
	more := len(list) - mostListed
	list = list[:min(len(list), mostListed)]
	if *run == "" {
		for _, m := range list {
			fmt.Println(clean(m.String()))
		}
	} else {
		o, err := r.run(ctx, in, tree, shell{run: *run})
		if err != nil {
			return err
		}
		if o.exit != 0 {
			return fmt.Errorf("the command fails without a planted mistake, with exit code %d, so it can say nothing:\n%s", o.exit, o.log)
		}
		var fates []string
		for _, m := range list { // one by one, so that a person sees each result when it is there
			fate, err := r.try(ctx, in, tree, []mutant{m}, []shell{{run: *run}}, 2*stopAfter*time.Second)
			if err != nil {
				return err
			}
			fates = append(fates, fate...)
			fmt.Println(clean(m.String() + ": " + fate[0]))
		}
		fmt.Println(tally(fates))
	}
	if more > 0 {
		fmt.Printf("%d more left out: the list stops at %d\n", more, mostListed)
	}
	return nil
}

// patchedTree writes the last commit with the patch to a new folder below dir. A patch that the last
// commit already has in it is fine too. The index of the repo stays as it is.
func patchedTree(ctx context.Context, clone, dir string, patch []byte) (string, error) {
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := git(ctx, clone, env, nil, "read-tree", "HEAD"); err != nil {
		return "", err
	}
	if _, err := git(ctx, clone, env, patch, "apply", "--cached", "-"); err != nil {
		if _, there := git(ctx, clone, env, patch, "apply", "--cached", "--check", "--reverse", "-"); there != nil {
			return "", fmt.Errorf("the patch does not fit the last commit, and it is not in it either: %w", err)
		}
	}
	id, err := git(ctx, clone, env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	l, err := list(ctx, clone, strings.TrimSpace(string(id)))
	if err != nil {
		return "", err
	}
	c := &change{clone: clone, now: l}
	if f := c.trick(); f != "" {
		return "", fmt.Errorf("the file name %q can take the place of another file", f)
	}
	return c.export(ctx, dir, "tree", l)
}
