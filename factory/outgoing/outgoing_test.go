package outgoing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
)

// planted is a token of a service that does not exist. Only the scanner of these tests knows its form. It is put
// together here, so that this file holds none itself.
var planted = "madeup" + "-" + strings.Repeat("c4", 12)

// program is gitleaks for these tests. It has the options that matter here: a comment allows a line unless it is told
// otherwise, and the word "nothing" in the settings turns its rule off.
const program = `#!/bin/sh
what=$1; where=$2; shift 2; allow=yes
while [ $# -gt 0 ]; do
	case $1 in
	--config) config=$2; shift ;;
	--report-path) report=$2; shift ;;
	--ignore-gitleaks-allow) allow=no ;;
	esac
	shift
done
[ -e .gitleaksignore ] && exit 9
[ -e .gitleaks.toml ] && exit 9
grep -q useDefault "$config" || grep -q nothing "$config" || exit 1
if [ "$what" = git ]; then
	git --git-dir="$where" log -p --all --no-renames --diff-merges=first-parent --format='commit %H'
else
	find "$where" -type f | sort | while read -r f; do echo "file ${f#./}"; grep -an madeup- "$f"; done
fi | awk -v allow=$allow -v off="$(grep -c nothing "$config")" '
	BEGIN { printf "[" }
	/^commit / { commit = $2 }
	/^file / { file = $2; next }
	/^\+\+\+ b\// { file = substr($0, 7); next }
	{ line = 1 }
	/^[0-9]+:/ { line = $0; sub(/:.*/, "", line) }
	(commit == "" || /^\+/) && /madeup-[0-9a-f]+/ && !(allow == "yes" && /gitleaks:allow/) && off == 0 {
		match($0, /madeup-[0-9a-f]+/)
		printf "%s{\"RuleID\":\"made-up-token\",\"File\":\"%s\",\"StartLine\":%d,\"Commit\":\"%s\",\"Secret\":\"%s\",\"Match\":\"%s\"}", sep, file, line, commit, substr($0, RSTART, RLENGTH), substr($0, RSTART, RLENGTH)
		sep = ","
	}
	END { print "]" }' > "$report"
`

// local runs the command of the gate on this machine, in a copy, as a sandbox does.
type local struct {
	ports.Sandbox
	bin   string
	ready error
	run   func(ctx context.Context, r ports.Run) (ports.Outcome, error) // in place of the command
	runs  []ports.Run
	saw   string // the files of the last run
}

func (l *local) Ready(context.Context, string) error { return l.ready }

func (l *local) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	l.runs = append(l.runs, r)
	if l.run != nil {
		return l.run(ctx, r)
	}
	if err := os.CopyFS(r.Result, os.DirFS(r.Source)); err != nil {
		return ports.Outcome{}, err
	}
	seen, _ := exec.Command("find", filepath.Join(r.Source, scanDir), "-type", "f").Output()
	l.saw = string(seen)
	cmd := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	cmd.Dir, cmd.Env = r.Result, []string{"PATH=" + l.bin + ":" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if e, ok := errors.AsType[*exec.ExitError](err); ok {
		return ports.Outcome{ExitCode: e.ExitCode()}, nil
	} else if err != nil {
		return ports.Outcome{}, fmt.Errorf("%w: %s", err, out)
	}
	return ports.Outcome{}, nil
}

// The gate itself is under test here, so nothing stands in for its sandbox.
func init() { Stand = nil }

func TestTheStandInIsOnlyInTestBinaries(t *testing.T) {
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(`package main

import "github.com/itumor/proofmill/factory/outgoing"

func main() {
	if outgoing.Stand != nil {
		panic("the program has a stand-in")
	}
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "go", "run", file).CombinedOutput(); err != nil {
		t.Errorf("%v: %s", err, out)
	}
}

// world is a forge on this disk with a clone of its repo.
type world struct {
	t        *testing.T
	box      *local
	gate     *Gate
	url, dir string
	base     string
}

func newWorld(t *testing.T, files map[string]string) *world {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gitleaks"), []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, box: &local{bin: bin}, url: filepath.Join(t.TempDir(), "forge.git"), dir: t.TempDir()}
	w.gate = New(ports.Env{Config: &config.Config{}}, w.box)
	w.git("init", "-q", "-b", "main")
	w.base = w.commit("first", files)
	w.git("clone", "-q", "--bare", w.dir, w.url)
	return w
}

func (w *world) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...)
	cmd.Dir = w.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) write(files map[string]string) {
	w.t.Helper()
	for name, text := range files {
		name = filepath.Join(w.dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)); err != nil {
			w.t.Fatal(err)
		}
	}
	w.git("add", "-A")
}

func (w *world) commit(message string, files map[string]string) string {
	w.t.Helper()
	w.write(files)
	w.git("commit", "-q", "--allow-empty", "-m", message)
	return w.git("rev-parse", "HEAD")
}

func (w *world) push() error {
	return w.gate.Push(w.t.Context(), Push{Dir: w.dir, URL: w.url, Commit: "HEAD", Branch: "proofmill/T-1", Base: w.base})
}

// arrived says whether the forge has any object with the token, also one that no branch names.
func (w *world) arrived() bool {
	w.t.Helper()
	out, err := exec.Command("git", "-C", w.url, "cat-file", "--batch-all-objects", "--batch").Output()
	if err != nil {
		w.t.Fatal(err)
	}
	return strings.Contains(string(out), planted)
}

func (w *world) branch() bool {
	return exec.Command("git", "-C", w.url, "rev-parse", "--verify", "-q", "refs/heads/proofmill/T-1").Run() == nil
}

// stopped wants one finding, and that nothing left.
func (w *world) stopped(err error, want Finding) {
	w.t.Helper()
	f := Is(err)
	if f == nil {
		w.t.Fatalf("no finding: %v", err)
	}
	if want.Rule = "made-up-token"; len(f.Findings) != 1 || f.Findings[0] != want {
		w.t.Errorf("findings %+v, not %+v", f.Findings, want)
	}
	if strings.Contains(err.Error(), planted) {
		w.t.Error("the error holds the value")
	}
	if w.branch() || w.arrived() {
		w.t.Error("something arrived at the forge")
	}
}

func TestAPushWithoutAFindingArrives(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.commit("second", map[string]string{"a": "two\n", "b/c": "new\n"})
	if err := w.push(); err != nil || !w.branch() {
		t.Fatal("not sent:", err)
	}
	runs := len(w.box.runs)
	if err := w.push(); err != nil || len(w.box.runs) != runs {
		t.Errorf("the same once more: %v, %d scans", err, len(w.box.runs)-runs)
	}
	r := w.box.runs[0]
	if !strings.Contains(r.Image, "gitleaks") || r.Limits.TimeoutS <= 0 {
		t.Errorf("%+v", r)
	}
}

func TestLineOfAFinding(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "1\n2\n3\n4\n5\n6\n"})
	c := w.commit("second", map[string]string{"a": "1\nnew\n2\n3\n4\n5\n" + planted + "\n6\n"})
	w.stopped(w.push(), Finding{File: "a", Line: 7, Commit: c})
}

func TestOlderCommitStopsThePush(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	c := w.commit("second", map[string]string{"a": "one\n" + planted + "\n"})
	w.commit("third", map[string]string{"a": "one\n"})
	w.stopped(w.push(), Finding{File: "a", Line: 2, Commit: c})
}

func TestCommitMessageIsScanned(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	c := w.commit("second\n\nuse "+planted, map[string]string{"a": "two\n"})
	w.stopped(w.push(), Finding{What: "the commit message", Line: 3, Commit: c})
}

func TestAMergeShowsOnlyWhatItBrings(t *testing.T) {
	start := func(t *testing.T) *world {
		w := newWorld(t, map[string]string{"a": "one\n"})
		w.git("checkout", "-qb", "work")
		w.commit("ours", map[string]string{"b": "ours\n"})
		w.git("checkout", "-q", "main")
		w.commit("theirs", map[string]string{"old": planted + "\n"}) // somebody else pushed it without us
		w.git("push", "-q", w.url, "main")
		w.base = w.git("rev-parse", "main")
		w.git("checkout", "-q", "work")
		w.git("merge", "-q", "--no-commit", "main")
		return w
	}
	w := start(t)
	w.commit("merge", nil)
	if err := w.push(); err != nil {
		t.Error("what the target branch has already stops the merge:", err)
	}
	w = start(t)
	c := w.commit("merge", map[string]string{"b": "ours\n" + planted + "\n"})
	if f := Is(w.push()); f == nil || len(f.Findings) != 1 || f.Findings[0].Commit != c || f.Findings[0].File != "b" || w.branch() {
		t.Errorf("%+v", f)
	}
}

func TestNoFileGetsPast(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		file  string
		line  int
	}{
		"marked binary":         {map[string]string{".gitattributes": "* binary\n", "x": planted}, "x", 1},
		"marked without a diff": {map[string]string{".gitattributes": "* -diff\n", "x": planted}, "x", 1},
		"zero bytes":            {map[string]string{"x": "\x00\n\x00" + planted}, "x", 2},
		"UTF-16":                {map[string]string{"x": strings.Join(strings.Split(planted, ""), "\x00")}, "x", 1},
		"like a program":        {map[string]string{"x": "\x7fELF\x02\x01\x01\n" + planted}, "x", 2},
		"in .gitleaks.toml":     {map[string]string{"sub/.gitleaks.toml": "# " + planted}, "sub/.gitleaks.toml", 1},
		"in .gitleaksignore":    {map[string]string{".gitleaksignore": "# " + planted}, ".gitleaksignore", 1},
		"no ASCII in the name":  {map[string]string{"größe.txt": planted}, "größe.txt", 1},
		"a long name":           {map[string]string{strings.Repeat("d/", 80) + "x": planted}, strings.Repeat("d/", 80) + "x", 1},
		"named like a picture":  {map[string]string{"logo.svg": planted}, "logo.svg", 1},
		"named like a document": {map[string]string{"d/a.PDF": "x\n" + planted}, "d/a.PDF", 2},
		"no end of the line":    {map[string]string{"x": "a\nb\n" + planted}, "x", 3},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, map[string]string{"a": "one\n"})
			w.stopped(w.push2(c.files), Finding{File: c.file, Line: c.line, Commit: w.git("rev-parse", "HEAD")})
		})
	}
}

// gitleaks itself passes over these names, so they must not reach it. The names that its rules need stay.
func TestNamesThatGitleaksPassesOver(t *testing.T) {
	for name, want := range map[string]bool{"logo.svg": false, "a/b.PNG": false, "a.pdf": false, "a.docx": false, "a.woff2": false, "a.zip": false,
		"main.go": true, "svg": true, "a.svg.go": true, "go.sum": true} {
		if keeps(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
}

func (w *world) push2(files map[string]string) error {
	w.commit("second", files)
	return w.push()
}

func TestANameThatIsASecret(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	err := w.push2(map[string]string{"x/" + planted + "/y": "two\n"})
	w.stopped(err, Finding{What: secretName, Commit: w.git("rev-parse", "HEAD")})
}

func TestChangeIsScannedBeforeTheCommit(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.write(map[string]string{"a": "one\ntwo\n"})
	if err := w.gate.Change(t.Context(), w.dir); err != nil {
		t.Error(err)
	}
	w.write(map[string]string{"a": "one\n" + planted + "\n"})
	w.stopped(w.gate.Change(t.Context(), w.dir), Finding{File: "a", Line: 2})
}

func TestRequestTextIsScanned(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	if err := w.gate.Texts(t.Context(), Target{}, Text{"the title", "fine"}, Text{"the text", "fine\ntoo"}); err != nil {
		t.Error(err)
	}
	w.stopped(w.gate.Texts(t.Context(), Target{}, Text{"the title", "fine"}, Text{"the text", "fine\n" + planted}), Finding{What: "the text", Line: 2})
	split := planted[:9] + "\u200b" + planted[9:]
	w.stopped(w.gate.Texts(t.Context(), Target{}, Text{"the title", split}), Finding{What: "the title", Line: 1})
}

func TestAllowCommentHasNoEffect(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.stopped(w.push2(map[string]string{"a": planted + " # gitleaks:allow\n"}), Finding{File: "a", Line: 1, Commit: w.git("rev-parse", "HEAD")})
}

func TestIgnoreFilesComeFromTheTargetBranch(t *testing.T) {
	const ignore = "a:made-up-token:2\n"
	leak := map[string]string{"a": "one\n" + planted + "\n"}
	with := func(name, text string) map[string]string { return map[string]string{"a": leak["a"], name: text} }
	for name, files := range map[string]map[string]string{".gitleaksignore": with(".gitleaksignore", ignore), ".gitleaks.toml": with(".gitleaks.toml", "# nothing\n")} {
		t.Run("the change brings "+name, func(t *testing.T) {
			w := newWorld(t, map[string]string{"a": "one\n"})
			w.stopped(w.push2(files), Finding{File: "a", Line: 2, Commit: w.git("rev-parse", "HEAD")})
			w.git("reset", "-q", "--soft", "HEAD^")
			w.stopped(w.gate.Change(t.Context(), w.dir), Finding{File: "a", Line: 2})
		})
		t.Run("the target branch has "+name, func(t *testing.T) {
			w := newWorld(t, map[string]string{"a": "one\n", name: files[name]})
			if err := w.push2(leak); err != nil || !w.branch() {
				t.Error(err)
			}
		})
	}
	// The other form of a line, and one that means another place.
	s := settings{ignore: map[string]bool{"abc:a:r:2": true, "b:r:1": true}}
	for f, want := range map[Finding]bool{{Rule: "r", File: "a", Line: 2, Commit: "abc"}: true, {Rule: "r", File: "a", Line: 2}: false,
		{Rule: "r", File: "a", Line: 2, Commit: "def"}: false, {Rule: "r", File: "b", Line: 1, Commit: "x"}: true, {Rule: "r", File: "b", Line: 2}: false} {
		if s.allowed(f) != want {
			t.Errorf("%+v", f)
		}
	}
	// Whoever copies the commit from the words of the error gets an entry that works.
	w := newWorld(t, map[string]string{"a": "one\n"})
	said := regexp.MustCompile(`rule (\S+) in (\S+), line (\d+), commit (\w+)`).FindStringSubmatch(fmt.Sprint(w.push2(leak)))
	if said == nil {
		t.Fatal("the error does not name the place")
	}
	work := w.git("rev-parse", "HEAD")
	w.git("reset", "-q", "--hard", w.base)
	w.base = w.commit("allow", map[string]string{".gitleaksignore": said[4] + ":" + said[2] + ":" + said[1] + ":" + said[3] + "\n"})
	w.git("push", "-q", w.url, "main")
	if err := w.gate.Push(t.Context(), Push{Dir: w.dir, URL: w.url, Commit: work, Branch: "proofmill/T-1", Base: w.base}); err != nil || !w.branch() {
		t.Error(err)
	}
	// A link could lead anywhere.
	w = newWorld(t, map[string]string{"a": "one\n"})
	os.Symlink("a", filepath.Join(w.dir, ".gitleaks.toml"))
	w.base = w.commit("link", nil)
	w.git("push", "-q", w.url, "main")
	if err := w.push2(map[string]string{"a": "two\n"}); err == nil || w.branch() || !strings.Contains(err.Error(), "no plain file") {
		t.Error(err)
	}
}

func TestNothingIsSentWithoutTheImage(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.commit("second", map[string]string{"a": "two\n"})
	w.box.ready = errors.New("the image of gitleaks is missing")
	for name, err := range map[string]error{"push": w.push(), "text": w.gate.Texts(t.Context(), Target{}, Text{"the text", "fine"}), "change": w.gate.Change(t.Context(), w.dir)} {
		if err == nil || !strings.Contains(err.Error(), "gitleaks did not look at it, so nothing was sent") || !strings.Contains(err.Error(), "image of gitleaks is missing") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := w.gate.Ready(t.Context()); err == nil {
		t.Error("it says that it is ready")
	}
	if w.branch() || len(w.box.runs) != 0 {
		t.Error("something arrived at the forge")
	}
}

func TestNothingIsSentWhenTheScanHangs(t *testing.T) {
	defer func(d time.Duration) { more = d }(more)
	more = 50 * time.Millisecond
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.commit("second", map[string]string{"a": "two\n"})
	w.gate.limits.TimeoutS = 0
	w.box.run = func(ctx context.Context, _ ports.Run) (ports.Outcome, error) {
		<-ctx.Done()
		return ports.Outcome{}, ctx.Err()
	}
	if err := w.push(); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "nothing was sent") || w.branch() {
		t.Error(err)
	}
}

func TestNothingIsSentAfterABadScan(t *testing.T) {
	report := func(text string) func(context.Context, ports.Run) (ports.Outcome, error) {
		return func(_ context.Context, r ports.Run) (ports.Outcome, error) {
			dir := filepath.Join(r.Result, outDir)
			return ports.Outcome{}, errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "000000.json"), []byte(text), 0o600))
		}
	}
	for name, run := range map[string]func(context.Context, ports.Run) (ports.Outcome, error){
		"exit code":    func(context.Context, ports.Run) (ports.Outcome, error) { return ports.Outcome{ExitCode: 1}, nil },
		"no report":    func(context.Context, ports.Run) (ports.Outcome, error) { return ports.Outcome{}, nil },
		"an empty one": report(""), "null": report("null"), "no JSON": report("[" + planted), "no list": report("{}"),
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, map[string]string{"a": "one\n"})
			w.commit("second", map[string]string{"a": "two\n"})
			w.box.run = run
			if err := w.push(); err == nil || Is(err) != nil || w.branch() || strings.Contains(err.Error(), planted) {
				t.Error(err)
			}
		})
	}
	t.Run("a place that nobody asked about", func(t *testing.T) {
		w := newWorld(t, map[string]string{"a": "one\n"})
		w.commit("second", map[string]string{"a": "two\n"})
		w.box.run = report(`[{"RuleID":"r ` + "`x`" + `","File":"../../etc","StartLine":-4}]`)
		if f := Is(w.push()); f == nil || w.branch() || f.Findings[0].Rule != "r-x-" {
			t.Errorf("%+v", f)
		}
	})
}

func TestAGateThatNobodySetIsClosed(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	w.commit("second", map[string]string{"a": "two\n"})
	w.gate = From(t.Context())
	if err := w.push(); err == nil || !strings.Contains(err.Error(), "no scanner is set") || w.branch() {
		t.Error(err)
	}
	if g := New(ports.Env{Config: &config.Config{}}, w.box); From(With(t.Context(), g)) != g {
		t.Error("the gate of the context is another one")
	}
}

func TestFindingNeverShowsTheValue(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	c := w.commit("see "+planted, map[string]string{"a": planted + "\n", planted: planted + "\n"})
	err := w.push()
	f := Is(err)
	if f == nil || len(f.Findings) != 4 {
		t.Fatalf("%v", err)
	}
	if all := fmt.Sprintf("%v %+v %#v %s", err, f.Findings, f, f.List()); strings.Contains(all, planted) {
		t.Error("the value is shown: " + all)
	}
	if !strings.Contains(err.Error(), "rule made-up-token in a, line 1, commit "+c) {
		t.Error(err)
	}
	many := &Found{Findings: make([]Finding, 13)}
	if !strings.HasSuffix(many.List(), "; and 3 more") {
		t.Error(many.List())
	}
}

func TestHistoryFindsWhatIsGone(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	first := w.commit("second", map[string]string{"a": "one\n" + planted + "\n"})
	w.commit("third", map[string]string{"a": "one\n"})
	w.git("checkout", "-qb", "side")
	said := w.commit("use "+planted, map[string]string{"b": "x\n"})
	w.git("checkout", "-q", "main")
	w.git("merge", "-q", "--no-ff", "-m", "merge", "side")
	w.git("tag", "light", first)
	w.git("tag", "-a", "-m", "release\n\nwith "+planted, "v1", first)
	w.git("push", "-q", w.url, "main", "side", "light", "v1")
	list, err := w.gate.History(t.Context(), w.url, nil, "main")
	if err != nil || len(list) != 3 {
		t.Fatalf("%+v %v", list, err)
	}
	for _, want := range []Finding{{File: "a", Commit: first}, {What: "the commit message", Commit: said}, {What: "the message of a tag", Commit: first}} {
		if !slices.ContainsFunc(list, func(f Finding) bool {
			return f.Rule == "made-up-token" && f.File == want.File && f.What == want.What && f.Commit == want.Commit
		}) {
			t.Errorf("%+v is not in %+v", want, list)
		}
	}
	empty := filepath.Join(t.TempDir(), "empty.git")
	w.git("init", "-q", "--bare", empty)
	if _, err := w.gate.History(t.Context(), empty, nil, "main"); !errors.Is(err, ErrEmpty) {
		t.Error(err)
	}
	if _, err := w.gate.History(t.Context(), empty+"x", nil, "main"); err == nil {
		t.Error("a repo that is not there has a clean history")
	}
}

// The token is one that no pattern of our own knows. Otherwise these tests would prove nothing about gitleaks.
func TestOnlyTheScannerKnowsTheToken(t *testing.T) {
	if kind := patch.FindSecret([]byte(planted), nil); kind != "" {
		t.Error(kind)
	}
}

// Finished work of an older version does not say where it began. All of it is looked at then.
func TestAPushWithoutABase(t *testing.T) {
	w := newWorld(t, map[string]string{"a": "one\n"})
	c := w.commit("second", map[string]string{"a": planted + "\n", ".gitleaks.toml": "# nothing\n"})
	for _, w.base = range []string{"", "gone"} {
		w.stopped(w.push(), Finding{File: "a", Line: 1, Commit: c})
	}

	w = newWorld(t, map[string]string{"a": planted + "\n"})
	w.base, w.url = "gone", filepath.Join(t.TempDir(), "other.git")
	w.git("init", "-q", "--bare", w.url)
	w.stopped(w.push(), Finding{File: "a", Line: 1, Commit: w.git("rev-parse", "HEAD")})
}
