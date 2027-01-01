// Package outgoing is the only way from the factory to a forge or a tracker: every push, and every title, text
// and comment. gitleaks looks at each of them first, in the sandbox. When it finds something, cannot start or
// runs out of time, nothing is sent. No finding and no error of this package holds the value that was found.
package outgoing

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/packs"
)

// Stand takes the place of every sandbox in the tests of this program, which have no Docker. Nothing else sets it.
var Stand ports.Sandbox

// In a test binary, and in no other, a stand-in that finds nothing is there from the start, so that a test which is
// not about the gate can push without Docker. The linker decides what testing.Testing says: no setting and no
// variable of the environment brings the stand-in into the program itself, whose gate stays closed without a scanner.
func init() {
	if testing.Testing() {
		Stand = blind{}
	}
}

// blind leaves the empty reports of a gitleaks that finds nothing.
type blind struct{ ports.Sandbox }

func (blind) Ready(context.Context, string) error { return nil }

func (blind) Run(_ context.Context, r ports.Run) (ports.Outcome, error) {
	dirs, err := os.ReadDir(filepath.Join(r.Source, scanDir))
	if err != nil {
		return ports.Outcome{}, err
	}
	reports := []string{"history"} // nobody reads it when there was no history to look at
	for _, d := range dirs {
		reports = append(reports, d.Name())
	}
	out := filepath.Join(r.Result, outDir)
	if err := os.MkdirAll(out, 0o700); err != nil {
		return ports.Outcome{}, err
	}
	for _, name := range reports {
		if err := os.WriteFile(filepath.Join(out, name+".json"), []byte("[]"), 0o600); err != nil {
			return ports.Outcome{}, err
		}
	}
	return ports.Outcome{}, nil
}

// Gate looks at what leaves the factory. A nil Gate lets nothing through.
type Gate struct {
	box    ports.Sandbox
	image  string
	limits contract.Limits
	err    error // why it cannot work
}

// New makes the gate of a route. box is the sandbox of the route, or nil for one of its own. What is wrong with
// the settings comes back when something shall be sent. No switch turns the gate off, also not that of
// deeper_checks, whose block only names the image.
func New(env ports.Env, box ports.Sandbox) *Gate {
	c := env.Config
	g := &Gate{box: box, limits: contract.Limits{CPU: c.Limit("check_cpus"), MemoryMB: int(c.Limit("check_memory_mb")), TimeoutS: 60 * int(c.Limit("check_minutes"))}}
	images, err := packs.Images(c.Feature("deeper_checks").Settings["images"])
	if err != nil {
		g.err = err
		return g
	}
	g.image = images["gitleaks"]
	if g.box == nil && Stand == nil {
		env.Data = "" // a command works beside a run, which holds the data folder of the route
		b, ok, err := ports.One[ports.Sandbox](env, "sandbox")
		if err == nil && !ok {
			err = errors.New("feature sandbox is off")
		}
		g.box, g.err = b, err
	}
	return g
}

type key struct{}

// With gives the gate to everything that works with ctx.
func With(ctx context.Context, g *Gate) context.Context { return context.WithValue(ctx, key{}, g) }

// From returns the gate of ctx, or one that lets nothing through.
func From(ctx context.Context) *Gate {
	g, _ := ctx.Value(key{}).(*Gate)
	return g
}

// Finding is one place that gitleaks named.
type Finding struct {
	Rule   string `json:"rule"`
	File   string `json:"file,omitempty"`
	What   string `json:"what,omitempty"` // in place of a file, such as "the title of the request"
	Line   int    `json:"line,omitempty"`
	Commit string `json:"commit,omitempty"`

	name string // the file whose name holds the value
}

func (f Finding) String() string {
	s := "rule " + f.Rule + " in " + cmp.Or(f.What, f.File)
	if f.Line > 0 {
		s += ", line " + strconv.Itoa(f.Line)
	}
	if f.Commit != "" {
		s += ", commit " + f.Commit // all of it, because an entry of .gitleaksignore needs all of it
	}
	return s
}

// secretName stands for the name of a file that is a secret itself.
const secretName = "a file whose name holds a secret"

// Found is the error of something that gitleaks does not let through.
type Found struct {
	Findings []Finding
	about    string
}

func (e *Found) Error() string { return "refused: " + e.about + ", so it was not sent: " + e.List() }

// List names the rules and the places.
func (e *Found) List() string {
	const most = 10
	var out []string
	for _, f := range e.Findings[:min(len(e.Findings), most)] {
		out = append(out, f.String())
	}
	if n := len(e.Findings) - most; n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(out, "; ")
}

// Is returns what gitleaks found, or nil when err says something else.
func Is(err error) *Found {
	f, _ := errors.AsType[*Found](err)
	return f
}

func refuse(about string, list []Finding) error {
	if len(list) == 0 {
		return nil
	}
	return ports.Final(&Found{Findings: list, about: about}) // it stays as it is, however often somebody asks
}

// Target is where the settings of gitleaks come from: a commit of the target branch in a git folder. Without one the
// rules of gitleaks itself count.
type Target struct {
	Dir    string
	Env    []string
	Commit string
}

const (
	configFile = ".gitleaks.toml"
	ignoreFile = ".gitleaksignore"
)

// settings are the only way to allow a false alarm.
type settings struct {
	config []byte
	ignore map[string]bool
}

func (t Target) settings(ctx context.Context) (s settings, err error) {
	s = settings{config: []byte("[extend]\nuseDefault = true\n"), ignore: map[string]bool{}}
	if t.Commit == "" {
		return s, nil
	}
	read := func(name string) ([]byte, bool, error) {
		out, err := patch.Git(ctx, t.Dir, t.Env, nil, "ls-tree", "-z", "--full-tree", t.Commit, "--", name)
		if err != nil {
			return nil, false, err
		}
		f := strings.Fields(string(out)) // mode, type, name of the blob, file
		if len(f) == 0 {
			return nil, false, nil
		}
		if len(f) < 3 || !strings.HasPrefix(f[0], "100") {
			return nil, false, ports.Final(fmt.Errorf("%s on the target branch is no plain file", name))
		}
		b, err := patch.Git(ctx, t.Dir, t.Env, nil, "cat-file", "blob", f[2])
		return b, true, err
	}
	if b, ok, err := read(configFile); err != nil {
		return s, err
	} else if ok {
		s.config = b
	}
	b, _, err := read(ignoreFile)
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			s.ignore[l] = true
		}
	}
	return s, err
}

// allowed has the two forms in which gitleaks itself writes a finding into its list.
func (s settings) allowed(f Finding) bool {
	if f.File == "" {
		return false
	}
	place := fmt.Sprintf("%s:%s:%d", f.File, f.Rule, f.Line)
	return s.ignore[place] || f.Commit != "" && s.ignore[f.Commit+":"+place]
}

// Text is a title, a text or a comment.
type Text struct{ What, Text string }

// Texts returns an error unless every one of them may be sent.
func (g *Gate) Texts(ctx context.Context, t Target, texts ...Text) error {
	set, err := t.settings(ctx)
	if err != nil {
		return failed(err)
	}
	return g.look(ctx, set, "gitleaks finds a secret in the text", func(b *bundle) error {
		b.folder("")
		for _, x := range texts {
			if err := b.text(x.What, x.Text); err != nil {
				return err
			}
		}
		return nil
	})
}

// Change looks at what is staged in clone against its HEAD, before anybody makes a commit of it.
func (g *Gate) Change(ctx context.Context, clone string) error {
	r := repo{dir: clone}
	base, err := r.line(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return failed(err)
	}
	set, err := Target{Dir: clone, Commit: base}.settings(ctx)
	if err != nil {
		return failed(err)
	}
	tree, err := r.line(ctx, "write-tree")
	if err != nil {
		return failed(err)
	}
	return g.look(ctx, set, "gitleaks finds a secret in the change", func(b *bundle) error {
		b.folder("")
		return b.added(ctx, r, tree, base)
	})
}

// Push is one commit for one branch of a forge.
type Push struct {
	Dir    string   // the git folder that has the commit
	Env    []string // for git, also the credential
	URL    string
	Commit string
	Branch string
	// Base is a commit of the target branch that came from the forge. The settings of gitleaks are read there, and
	// what it holds is no news to the forge. When it is empty or not there, the whole push is looked at, with the rules
	// of gitleaks. So never put a guess here, such as HEAD of a folder that can hold the work already.
	Base string
	// Ask is the last question, directly before the push and after the scan, which can take minutes. With an error
	// nothing is sent. Nil: nobody has to be asked.
	Ask func(context.Context) error
}

// Check looks at every commit that the forge does not have yet, and at its message. commit is the full name of p.Commit.
func (g *Gate) Check(ctx context.Context, p Push) (commit string, err error) {
	r := repo{p.Dir, p.Env}
	if commit, err = r.line(ctx, "rev-parse", "--verify", p.Commit+"^{commit}"); err != nil {
		return "", failed(err)
	}
	// Finished work of an older version has no base. Then all of it counts as new, and nothing is allowed.
	var known []string
	base := ""
	if p.Base != "" {
		if base, err = r.line(ctx, "rev-parse", "--verify", "--quiet", p.Base+"^{commit}"); err == nil {
			known = []string{base}
		} else if base = ""; ctx.Err() != nil {
			return "", failed(ctx.Err())
		}
	}
	set, err := Target{p.Dir, p.Env, base}.settings(ctx)
	if err != nil {
		return "", failed(err)
	}
	refs, err := r.git(ctx, nil, "ls-remote", "--", p.URL)
	if err != nil {
		return "", err // the forge is away, which has nothing to do with gitleaks
	}
	ask := commit + "\n"
	for _, k := range known {
		ask += "^" + k + "\n"
	}
	for _, l := range strings.Split(string(refs), "\n") {
		if there, _, ok := strings.Cut(l, "\t"); ok {
			ask += "^" + there + "\n"
		}
	}
	list, err := r.git(ctx, []byte(ask), "rev-list", "--parents", "--ignore-missing", "--stdin")
	if err != nil {
		return "", failed(err)
	}
	commits := strings.Split(strings.TrimSpace(string(list)), "\n")
	if commits[0] == "" {
		return commit, nil // it has all of them
	}
	return commit, g.look(ctx, set, "gitleaks finds a secret in a commit", func(b *bundle) error {
		for _, l := range commits {
			all := strings.Fields(l) // the commit and its parents
			b.folder(all[0])
			message, err := r.git(ctx, nil, "log", "-1", "--no-show-signature", "--format=%B", all[0])
			if err != nil {
				return err
			}
			if err := b.text("the commit message", string(message)); err != nil {
				return err
			}
			if err := b.added(ctx, r, all[0], append(all[1:], known...)...); err != nil {
				return err
			}
		}
		return nil
	})
}

// Push sends the commit when Check lets it through. It never forces.
func (g *Gate) Push(ctx context.Context, p Push) error {
	commit, err := g.Check(ctx, p)
	if err != nil {
		return err
	}
	if p.Ask != nil {
		if err := p.Ask(ctx); err != nil {
			return err
		}
	}
	_, err = patch.Git(ctx, p.Dir, p.Env, nil, "push", "--quiet", p.URL, commit+":refs/heads/"+p.Branch)
	return err
}

// Reservation is the commit that says which factory works on a ticket. It has no file, and its message holds only
// the key of the ticket and the random name of the factory.
type Reservation struct {
	Dir    string   // the git folder that has the commit and the one before it
	Env    []string // for git, also the credential
	URL    string
	Commit string
	Key    string // of the ticket
	Name   string // the random name of the factory; empty: the ticket is free
	After  string // the commit on the server that this one follows; empty: there is none
}

var (
	reserved  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`) // what the intake allows as a key
	nameless  = regexp.MustCompile(`^([0-9a-f]{16})?$`)
	rejection = regexp.MustCompile(`\[(remote )?rejected\]`)
)

// reservedBy stands for the author of each reservation. The date is fixed too, because the clock and the time zone of
// a computer say something about it.
const reservedBy = "proofmill <proofmill@localhost> 946684800 +0000"

// Text is the whole commit as git stores it. tree is the name of the tree without a file.
func (p Reservation) Text(tree string) string {
	after, message := "", p.Key
	if p.After != "" {
		after = "parent " + p.After + "\n"
	}
	if p.Name != "" {
		message += " " + p.Name
	}
	return "tree " + tree + "\n" + after + "author " + reservedBy + "\ncommitter " + reservedBy + "\n\n" + message + "\n"
}

// ErrRefused marks the error of a reservation that the server answered with no: somebody else was faster, or it does
// not accept the ref.
var ErrRefused = errors.New("the server refused the reservation")

type refusedError struct{ error }

func (refusedError) Is(target error) bool { return target == ErrRefused }
func (e refusedError) Unwrap() error      { return e.error }

// scannedOnce holds the texts of reservations in which gitleaks found nothing, because a renewal sends the same text
// every few minutes.
var scannedOnce sync.Map

// Reserve pushes a reservation to the ref of its ticket, and nothing but a reservation. The server takes it only when
// the ref still shows After. With unclear, no answer came, so the server may have it all the same.
func (g *Gate) Reserve(ctx context.Context, p Reservation) (unclear bool, err error) {
	if !reserved.MatchString(p.Key) || !nameless.MatchString(p.Name) {
		return false, ports.Final(errors.New("a reservation holds only the key of a ticket and the random name of a factory"))
	}
	r := repo{p.Dir, p.Env}
	commit, err := r.line(ctx, "rev-parse", "--verify", p.Commit+"^{commit}")
	if err != nil {
		return false, err
	}
	tree, err := r.line(ctx, "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return false, err
	}
	if raw, err := r.git(ctx, nil, "cat-file", "commit", commit); err != nil {
		return false, err
	} else if string(raw) != p.Text(tree) {
		return false, ports.Final(errors.New("the commit is no plain reservation, so it was not sent"))
	}
	image := ""
	if g != nil {
		image = g.image
	}
	message := p.Text("")
	message = message[strings.Index(message, "\n\n")+2:]
	if _, done := scannedOnce.Load(image + "\n" + message); !done {
		if err := g.Texts(ctx, Target{}, Text{What: "the reservation of the ticket", Text: message}); err != nil {
			return false, err
		}
		scannedOnce.Store(image+"\n"+message, true)
	}
	_, err = patch.Git(ctx, p.Dir, p.Env, nil, "push", "--quiet", "--", p.URL, commit+":refs/proofmill/tickets/"+p.Key)
	if err != nil && rejection.MatchString(err.Error()) {
		return false, refusedError{err}
	}
	return err != nil, err
}

// ErrEmpty says that a repo has no commit yet.
var ErrEmpty = errors.New("the repo has no commit yet")

// History looks once at everything that a repo has on its branches and tags. branch is the target branch.
func (g *Gate) History(ctx context.Context, url string, env []string, branch string) ([]Finding, error) {
	b, err := newBundle()
	if err != nil {
		return nil, err
	}
	defer b.end()
	r := repo{dir: filepath.Join(b.dir, historyDir)}
	if _, err := patch.Git(ctx, b.dir, env, nil, "clone", "--quiet", "--bare", "--", url, r.dir); err != nil {
		return nil, err
	}
	if out, err := r.git(ctx, nil, "rev-list", "--all", "-n", "1"); err != nil {
		return nil, err
	} else if len(out) == 0 {
		return nil, ErrEmpty
	}
	if _, err := r.git(ctx, nil, "remote", "remove", "origin"); err != nil {
		return nil, err
	}
	target, err := r.line(ctx, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return nil, err
	}
	set, err := Target{Dir: r.dir, Commit: target}.settings(ctx)
	if err != nil {
		return nil, err
	}
	b.folder("")
	names, err := r.git(ctx, nil, "log", "-z", "--all", "--no-renames", "--name-only", "--format=")
	if err != nil {
		return nil, err
	}
	all := strings.Split(strings.ReplaceAll(string(names), "\n", " "), "\x00")
	slices.Sort(all)
	if err := b.names(slices.Compact(all)); err != nil {
		return nil, err
	}
	messages, err := r.git(ctx, nil, "log", "-z", "--all", "--no-show-signature", "--format=%H%n%B")
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	var of []Finding
	for _, m := range strings.Split(string(messages), "\x00") {
		id, message, _ := strings.Cut(m, "\n")
		for i, l := range strings.Split(message, "\n") {
			text.WriteString(l + "\n")
			of = append(of, Finding{What: "the commit message", Line: i + 1, Commit: id})
		}
	}
	// A tag can have a message of its own. The commit is the one that it names.
	tags, err := r.git(ctx, nil, "for-each-ref", "--format=%(objecttype) %(*objectname)%0a%(contents)%00", "refs/tags")
	if err != nil {
		return nil, err
	}
	for _, m := range strings.Split(string(tags), "\x00") {
		head, message, _ := strings.Cut(strings.TrimPrefix(m, "\n"), "\n")
		id, own := strings.CutPrefix(head, "tag ")
		if !own {
			continue
		}
		for i, l := range strings.Split(message, "\n") {
			text.WriteString(l + "\n")
			of = append(of, Finding{What: "the message of a tag", Line: i + 1, Commit: id})
		}
	}
	if err := b.put("", []byte(text.String()), of); err != nil {
		return nil, err
	}
	list, err := g.scan(ctx, set, b)
	if err != nil {
		return nil, err
	}
	// A merge shows the lines of its branch once more.
	merges, err := r.git(ctx, nil, "rev-list", "--all", "--merges")
	if err != nil {
		return nil, err
	}
	merge := map[string]bool{}
	for _, m := range strings.Fields(string(merges)) {
		merge[m] = true
	}
	return slices.DeleteFunc(slices.Clone(list), func(f Finding) bool {
		return f.File != "" && merge[f.Commit] && slices.ContainsFunc(list, func(o Finding) bool { return o.Rule == f.Rule && o.File == f.File && !merge[o.Commit] })
	}), nil
}

// Ready says why nothing could be sent now, or nil.
func (g *Gate) Ready(ctx context.Context) error {
	box, err := g.open()
	if err != nil {
		return err
	}
	return box.Ready(ctx, g.image)
}

func (g *Gate) open() (ports.Sandbox, error) {
	switch {
	case g != nil && g.err != nil:
		return nil, ports.Final(g.err)
	case Stand != nil:
		return Stand, nil
	case g == nil || g.box == nil:
		return nil, ports.Final(errors.New("no scanner is set"))
	}
	return g.box, nil
}

func failed(err error) error {
	return fmt.Errorf("gitleaks did not look at it, so nothing was sent: %w", err)
}

// look fills a bundle, lets gitleaks look at it and returns nil only when it finds nothing.
func (g *Gate) look(ctx context.Context, set settings, about string, fill func(*bundle) error) error {
	b, err := newBundle()
	if err != nil {
		return failed(err)
	}
	defer b.end()
	if err := fill(b); err != nil {
		return failed(err)
	}
	list, err := g.scan(ctx, set, b)
	if err != nil {
		return failed(err)
	}
	return refuse(about, list)
}

// The folders of a bundle in the sandbox.
const (
	scanDir    = "scan"
	outDir     = "out"
	historyDir = "history.git"
	rulesFile  = "rules.toml"
)

// script runs gitleaks once in each folder, so that the paths in its settings fit. A comment "gitleaks:allow" has no
// effect. It removes nothing, because an external sandbox gives back a patch, and that shall hold only the reports.
const script = `here=$(pwd)
mkdir -p ` + outDir + ` || exit 3
look() {
	name=$1
	shift
	gitleaks "$@" --config "$here/` + rulesFile + `" --ignore-gitleaks-allow --no-banner --redact --exit-code 0 --report-format json --report-path "$here/` + outDir + `/$name.json"
}
for d in ` + scanDir + `/*/; do
	(cd "$d" && look "$(basename "$d")" dir .) || exit 3
done
if [ -d ` + historyDir + ` ]; then
	look history git ` + historyDir + ` --log-opts="--all --full-history --no-renames --no-ext-diff --no-textconv --diff-merges=first-parent" || exit 3
fi`

// more is the time beside that of the scan itself, for the start and the end of the sandbox.
var more = 2 * time.Minute

// plan is what an external sandbox wants to see. gitleaks reads none of it.
var plan = contract.Plan{Scope: "Look for secrets before anything is sent", RiskClass: "code", ExpectedResult: "a report",
	Changes: []contract.Change{{Repo: "outgoing", Files: []string{outDir + "/"}}}, AcceptanceChecks: []contract.Check{{Name: "gitleaks", Command: "true"}}}

// scan runs gitleaks on b. Whatever it does not understand is an error, so that nothing passes by mistake.
func (g *Gate) scan(ctx context.Context, set settings, b *bundle) ([]Finding, error) {
	box, err := g.open()
	if err != nil {
		return nil, err
	}
	limits := contract.Limits{}
	image := ""
	if g != nil {
		limits, image = g.limits, g.image
	}
	if err := os.WriteFile(filepath.Join(b.dir, rulesFile), set.config, 0o600); err != nil {
		return nil, err
	}
	result, err := os.MkdirTemp("", "proofmill-report-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(result)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(limits.TimeoutS)*time.Second+more)
	defer cancel()
	if err := box.Ready(ctx, image); err != nil {
		return nil, err
	}
	o, err := box.Run(ctx, ports.Run{Image: image, Source: b.dir, Plan: plan, Limits: limits, Result: result, Command: []string{"sh", "-c", script}})
	if err != nil {
		return nil, err
	}
	if o.ExitCode != 0 { // its output is not repeated, because nobody knows what is in it
		return nil, ports.Final(fmt.Errorf("gitleaks ended with exit code %d; look at %s on the target branch, if there is one, and at the image %s", o.ExitCode, configFile, image))
	}
	root, err := os.OpenRoot(result)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var list []Finding
	for i, f := range b.folders {
		reports, err := read(root, folderName(i))
		if err != nil {
			return nil, err
		}
		for _, r := range reports {
			list = append(list, f.finding(r))
		}
	}
	if _, err := os.Stat(filepath.Join(b.dir, historyDir)); err == nil {
		reports, err := read(root, "history")
		if err != nil {
			return nil, err
		}
		for _, r := range reports {
			list = append(list, Finding{Rule: rule(r.RuleID), File: r.File, Line: r.StartLine, Commit: r.Commit})
		}
	}
	return tidy(list, set), nil
}

// tidy leaves out what the target branch allows, and hides each name that is a secret.
func tidy(list []Finding, set settings) (out []Finding) {
	hidden := map[string]bool{}
	for _, f := range list {
		hidden[f.name] = f.name != ""
	}
	for _, f := range list {
		if set.allowed(f) {
			continue
		}
		if f.File != "" && (hidden[f.File] || patch.FindSecret([]byte(f.File), nil) != "") {
			f.File, f.What = "", secretName
		}
		f.name, f.File = "", printable(f.File)
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

func printable(s string) string {
	return strings.Map(func(c rune) rune {
		if !strconv.IsPrint(c) {
			return '?'
		}
		return c
	}, s)
}

var notRule = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// rule makes the name of a rule fit for every place that shows it.
func rule(id string) string {
	id = notRule.ReplaceAllString(id, "-")
	return cmp.Or(id[:min(len(id), 80)], "without a name")
}

// report is what we read of a finding. The fields that could hold the value are not even listed.
type report struct {
	RuleID, File, Commit string
	StartLine            int
}

const maxReport = 64 << 20

func read(root *os.Root, name string) (list []report, err error) {
	bad := func(error) error { return errors.New("gitleaks left no report that can be read") } // the cause could repeat a part of it
	f, err := root.Open(path.Join(outDir, name+".json"))
	if err != nil {
		return nil, bad(err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxReport+1))
	if err != nil || len(raw) > maxReport || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) || json.Unmarshal(raw, &list) != nil {
		return nil, bad(err)
	}
	return list, nil
}

// bundle is the folder that goes into the sandbox.
type bundle struct {
	dir     string
	word    string // no repo has a folder with this name
	folders []*folder
}

// folder is what gitleaks looks at in one go: a commit, a change or some texts.
type folder struct {
	commit string
	root   string
	of     map[string][]Finding // for each file that lies there, the place of each of its lines
}

func newBundle() (*bundle, error) {
	dir, err := os.MkdirTemp("", "proofmill-outgoing-")
	return &bundle{dir: dir, word: strings.ToLower(rand.Text())}, err
}

func (b *bundle) end() { os.RemoveAll(b.dir) }

func folderName(i int) string { return fmt.Sprintf("%06d", i) }

func (b *bundle) folder(commit string) {
	b.folders = append(b.folders, &folder{commit: commit, root: filepath.Join(b.dir, scanDir, folderName(len(b.folders))), of: map[string][]Finding{}})
}

// finding gives a finding its real place. One in a file that nobody put there stays a finding.
func (f *folder) finding(r report) Finding {
	out := Finding{What: "a place that gitleaks did not name well", Commit: f.commit}
	if of := f.of[path.Clean(r.File)]; len(of) > 0 {
		out = of[min(max(r.StartLine-1, 0), len(of)-1)]
	}
	out.Rule = rule(r.RuleID)
	return out
}

// text adds a text. An invisible space, which keeps a word from becoming a link, must not split a secret.
func (b *bundle) text(what, text string) error {
	text = strings.ReplaceAll(text, "\u200b", "")
	of := make([]Finding, strings.Count(text, "\n")+1)
	for i := range of {
		of[i] = Finding{What: what, Line: i + 1, Commit: b.folders[len(b.folders)-1].commit}
	}
	return b.put("", []byte(text), of)
}

// names adds the names of files, one on each line, because a name can be a secret too.
func (b *bundle) names(names []string) error {
	of := make([]Finding, len(names)+1)
	var text strings.Builder
	for i, n := range names {
		text.WriteString(strings.ReplaceAll(n, "\n", " ") + "\n")
		of[i] = Finding{What: secretName, name: n, Commit: b.folders[len(b.folders)-1].commit}
	}
	of[len(names)] = Finding{What: secretName}
	return b.put("", []byte(text.String()), of)
}

var special = regexp.MustCompile(`(?i)gitleaks\.toml|\.gitleaksignore`)

// passed are the endings of pictures, fonts, documents and programs, which the rules of gitleaks itself pass over
// whatever the file holds. A name must not decide whether a text is looked at.
var passed = regexp.MustCompile(`(?i)\.(bmp|gif|jpe?g|png|svg|tiff?|eot|[ot]tf|woff2?|docx?|xlsx?|pdf|bin|socket|vsidx|v2|suo|wsuo|dll|pdb|exe|gltf|zip)$`)

// keeps reports whether a file may lie in the sandbox under its own name, which the rules for paths need. The
// settings of gitleaks must not be found there, .git does not reach the sandbox, and a tar of a small system loses
// long names and other letters, so that one file could take the place of another.
func keeps(name string) bool {
	return name != "" && len(name) < 100 && filepath.IsLocal(name) && !special.MatchString(name) && !passed.MatchString(name) &&
		!strings.ContainsFunc(name, func(c rune) bool { return c < ' ' || c > '~' || c == '\\' }) &&
		!slices.ContainsFunc(strings.Split(name, "/"), func(p string) bool { return strings.EqualFold(p, ".git") })
}

// put writes data for gitleaks. of has the place of each line of data. The first line of the file is a long blank one: gitleaks passes over
// a file that begins like a program or an archive. Zero bytes go, so that UTF-16 reads like ASCII.
func (b *bundle) put(name string, data []byte, of []Finding) error {
	f := b.folders[len(b.folders)-1]
	const pad, iso, mark = 600, 32769, "CD001" // the mark of an image of a disc stands far behind the beginning
	blank := pad
	data = bytes.ReplaceAll(data, []byte{0}, nil)
	if at := iso - pad - 1; len(data) >= at+len(mark) && string(data[at:at+len(mark)]) == mark {
		blank++
	}
	data = slices.Concat(bytes.Repeat([]byte(" "), blank), []byte("\n"), data)
	of = append([]Finding{of[0]}, of...)
	write := func(name string) error {
		file := filepath.Join(f.root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		w, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return errors.Join(err, w.Close())
	}
	if keeps(name) && write(name) == nil { // it can fail where a and A are one file
		f.of[name] = of
		return nil
	}
	name = fmt.Sprintf("%s/%d.txt", b.word, len(f.of))
	f.of[name] = of
	return write(name)
}

// added adds the lines that the tree now has and none of the others has at that place, and the names of these files.
// So a merge shows only what it brings itself, and what the target branch has already is no news.
func (b *bundle) added(ctx context.Context, r repo, now string, before ...string) error {
	if len(before) == 0 {
		empty, err := r.line(ctx, "hash-object", "-t", "tree", "--stdin")
		if err != nil {
			return err
		}
		before = []string{empty}
	}
	slices.Sort(before)
	before = slices.Compact(before)
	var blob map[string]string
	olds := map[string][]string{} // for each file the blobs that it had
	for i, old := range before {
		raw, err := r.git(ctx, nil, "diff-tree", "-r", "--raw", "-z", "--no-abbrev", "--no-renames", old, now)
		if err != nil {
			return err
		}
		changed := map[string]string{}
		fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		for n := 0; n+1 < len(fields); n += 2 {
			m, file := strings.Fields(strings.TrimPrefix(fields[n], ":")), fields[n+1] // two modes, two blobs, what happened
			if len(m) < 5 {
				return errors.New("git shows a list of changes that cannot be read")
			}
			if m[1] == "000000" || m[1] == "160000" { // deleted, or a submodule, which has no content here
				continue
			}
			changed[file] = m[3]
			if m[0] != "000000" && m[0] != "160000" {
				olds[file] = append(olds[file], m[2])
			}
		}
		if i == 0 {
			blob = changed
			continue
		}
		for file := range blob {
			if changed[file] == "" {
				delete(blob, file)
			}
		}
	}
	files := make([]string, 0, len(blob))
	for file := range blob {
		files = append(files, file)
	}
	slices.Sort(files)
	if err := b.names(files); err != nil {
		return err
	}
	commit := b.folders[len(b.folders)-1].commit
	for _, file := range files {
		data, err := r.git(ctx, nil, "cat-file", "blob", blob[file])
		if err != nil {
			return err
		}
		lines := bytes.SplitAfter(data, []byte("\n"))
		fresh := make([]bool, len(lines))
		for i := range fresh {
			fresh[i] = true
		}
		for _, old := range slices.Compact(olds[file]) {
			if err := r.keepNew(ctx, old, blob[file], fresh); err != nil {
				return err
			}
		}
		var text []byte
		var of []Finding
		for i, l := range lines {
			if !fresh[i] || len(l) == 0 && len(of) > 0 {
				continue
			}
			place := Finding{File: file, Line: i + 1, Commit: commit}
			if i > 0 && !fresh[i-1] && len(of) > 0 { // two places of a file are no text together
				text, of = append(text, '\n'), append(of, place)
			}
			text, of = append(text, l...), append(of, place)
		}
		if len(of) == 0 { // only its mode is new, or lines went away
			continue
		}
		if err := b.put(file, text, of); err != nil {
			return err
		}
	}
	return nil
}

// repo is a git folder on this machine.
type repo struct {
	dir string
	env []string
}

func (r repo) git(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return patch.Git(ctx, r.dir, r.env, stdin, args...)
}

func (r repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.git(ctx, nil, args...)
	return strings.TrimSpace(string(out)), err
}

var hunk = regexp.MustCompile(`(?m)^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// keepNew clears fresh for each line of the blob now that the blob old has too. The numbers come from git and the
// text from the blob itself, so no line of a file can pass for the head of a part.
func (r repo) keepNew(ctx context.Context, old, now string, fresh []bool) error {
	diff, err := r.git(ctx, nil, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--text", "--unified=0", "--inter-hunk-context=0", old, now)
	if err != nil {
		return err
	}
	in := make([]bool, len(fresh))
	for _, h := range hunk.FindAllSubmatch(diff, -1) {
		first, err := strconv.Atoi(string(h[1]))
		count := 1
		if err == nil && len(h[2]) > 0 {
			count, err = strconv.Atoi(string(h[2]))
		}
		if err != nil || count > 0 && (first < 1 || first-1+count > len(in)) {
			return errors.New("git shows lines that the file does not have")
		}
		for i := range count {
			in[first-1+i] = true
		}
	}
	for i := range fresh {
		fresh[i] = fresh[i] && in[i]
	}
	return nil
}
