package checks

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/packs"
)

// A check is stopped after limits.check_minutes. The sandbox itself stops grace seconds later, so that a
// test that hangs is a failed test and goes back to the worker.
const grace = 60

const (
	maxLog = 8 << 10
	maxOut = 32 << 20
	// The sandbox keeps the last 64 kB of the output. ponytail: a suite whose packed names need
	// more than this, some ten thousand tests, is compared by its count alone.
	maxNames = 40 << 10
	// maxFailed is the limit of the lines that name failed tests, as wrap has it.
	maxFailed = 2000
)

// wrap runs $1 and keeps the end of its output. With the pattern $2 it also counts matching lines.
// It always prints the count behind $3, a word that the code under test does not know: without that word
// the command never began, or its container died. A test that TAP
// calls skipped did not run, so it does not count. The matching lines follow, packed, without what
// differs between two runs of the same test: its number, time, port or random id, and the folder
// that python counts from.
//
// Of a command that failed, the lines of the whole output that name failed tests come first, between two
// lines with $3, because the end of a long output often shows only tests that passed.
//
// Its files have the process in their name, because the tests of this repo run wrap inside of wrap.
const wrap = `log=/tmp/proofmill.$$.log
t=
command -v timeout >/dev/null 2>&1 && t="timeout -s KILL $4"
$t sh -c "$1" >"$log" 2>&1 </dev/null
rc=$?
if [ $rc != 0 ]; then
	f=$(tr -d '\000' <"$log" | LC_ALL=C grep -E -- '--- FAIL: |^FAIL[[:space:]].*\[(build|setup) failed\]|^(FAIL|ERROR): [^ ]+ \(|^(FAILED|ERROR) [^ ]+\.py|::.* FAILED|^ *not ok [0-9]+' | grep -viE ' # (skip|todo)' | cut -c 1-200 | head -c 2000)
	[ -z "$f" ] || printf '%s:failed\n%s\n%s:end\n' "$3" "$f" "$3"
fi
tail -c 20000 "$log"
if [ -n "$2" ]; then
	grep -E -- "$2" "$log" | grep -viE ' # (skip|todo)' >/tmp/proofmill.$$.passed
	printf '\n%s %s\n' "$3" "$(grep -c '' /tmp/proofmill.$$.passed)"
	z=$(sed -E 's/^.*(--- PASS: )/\1/; s/ *\([0-9.]+m?s\)//; s/^( *)ok [0-9]+/\1ok/; s/ # time=.*//; s/ *\[ *[0-9]+%\]//; s/^([A-Za-z0-9_]+) \(([^()]*\.)?([^.()]+\.[^.()]+)\)/\1 (\3)/; s/[0-9a-fA-F]{8}-[0-9a-fA-F-]{27}|[0-9a-f]{12,}|[0-9]{4,}/#/g' /tmp/proofmill.$$.passed | gzip -9 2>/dev/null | base64 2>/dev/null | tr -d '\n')
	[ ${#z} -gt $5 ] || printf '%s\n' "$z"
else
	printf '\n%s 0\n' "$3"
fi
[ $rc = 125 ] && rc=1
exit $rc`

// base is what a command did before the change. It is the same for every round and job.
type outcome struct {
	exit, passed int
	names        string // the passed tests
	failed       string // the lines that name failed tests
	step         int    // the step of a check that ended it
	again        bool   // whether this is a second run, because the first one was killed
	cut          bool   // the wrapper did not come to its end, so passed and names say nothing
	log          string
	out          map[string][]byte
}

// runner starts commands of packs and repos in fresh sandboxes.
type runner struct {
	packs  []packs.Pack
	images map[string]string
	limits contract.Limits

	mu   sync.Mutex
	base map[string]outcome
}

func newRunner(e ports.Env, names []string) (*runner, error) {
	p, err := packs.Load(e.Config.Dir, names)
	if err != nil {
		return nil, err
	}
	images, err := packs.Images(e.Settings["images"])
	limits := contract.Limits{CPU: e.Config.Limit("check_cpus"), MemoryMB: int(e.Config.Limit("check_memory_mb")), TimeoutS: 60*int(e.Config.Limit("check_minutes")) + grace}
	return &runner{packs: p, images: images, limits: limits, base: map[string]outcome{}}, err
}

// used returns the packs that fit the repo, and the repo's own checks from the base commit.
func (r *runner) used(c *change, base string) ([]packs.Pack, error) {
	var out []packs.Pack
	for _, p := range r.packs {
		if len(p.When) == 0 || c.has(p.When) {
			out = append(out, p)
		}
	}
	root, err := os.OpenRoot(base) // no symbolic link of the repo leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	b, err := root.ReadFile(".proofmill/checks.yaml")
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := packs.Parse(b, nil)
	if err != nil {
		return nil, fmt.Errorf(".proofmill/checks.yaml in the base is broken: %w", err)
	}
	p.Name = "repo"
	return append(out, p), nil
}

type shell struct {
	image, run, passed string
	pack               fs.FS
	in                 map[string][]byte // files for .proofmill-run
	out                bool              // whether .proofmill-run/out comes back
}

// run starts one command in tree. Everything it needs beside the tree is in .proofmill-run.
func (r *runner) run(ctx context.Context, in ports.CheckIn, tree string, c shell) (outcome, error) {
	image := c.image
	if known, ok := r.images[image]; ok {
		image = known
	}
	if image == "" {
		image = in.Image
	}
	if image != in.Image {
		if err := in.Sandbox.Ready(ctx, image); err != nil {
			return outcome{}, err
		}
	}
	dir := filepath.Join(tree, runDir)
	if err := os.RemoveAll(dir); err != nil {
		return outcome{}, err
	}
	defer os.RemoveAll(dir)
	for _, d := range []string{"out", "base", "pack"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return outcome{}, err
		}
	}
	if c.pack != nil {
		if err := copyPack(filepath.Join(dir, "pack"), c.pack); err != nil {
			return outcome{}, err
		}
	}
	for name, b := range c.in {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), b, 0o600); err != nil {
			return outcome{}, err
		}
	}
	job := ports.Run{Image: image, Source: tree, Plan: in.Plan, Ticket: in.Ticket, Limits: r.limits}
	word := rand.Text()
	job.Command = []string{"sh", "-c", wrap, "sh", c.run, c.passed, word, strconv.Itoa(r.limits.TimeoutS - grace), strconv.Itoa(maxNames)}
	if c.out {
		var remove func() error
		var err error
		if job.Result, remove, err = scratch.Dir("proofmill-out-"); err != nil {
			return outcome{}, err
		}
		defer remove()
	}
	o, err := in.Sandbox.Run(ctx, job)
	if err != nil {
		return outcome{}, err
	}
	res := outcome{exit: o.ExitCode, log: o.Log, cut: o.ExitCode != 0 && o.Log != ""} // a provider may keep no log
	if front, rest, ok := strings.Cut(res.log, word+":failed\n"); ok {
		if lines, end, ok := strings.Cut(rest, "\n"+word+":end\n"); ok {
			if len(lines) >= maxFailed { // the last one may be cut
				lines = lines[:max(strings.LastIndex(lines, "\n"), 0)]
			}
			res.failed, res.log = strings.TrimSpace(readable(lines)), front+end
		}
	}
	if i := strings.LastIndex(res.log, "\n"+word+" "); i >= 0 {
		count, names, _ := strings.Cut(res.log[i+len(word)+2:], "\n")
		res.passed, _ = strconv.Atoi(strings.TrimSpace(count))
		res.names = unpack(names)
		res.log, res.cut = res.log[:i], false
	}
	res.log = withFailed(res.failed, skew.ReplaceAllString(res.log, ""))
	if res.cut && res.exit != killed { // such as a Docker that was away for a moment
		return outcome{}, fmt.Errorf("the sandbox ended with exit code %d before the command did: %s", res.exit, res.log)
	}
	if c.out {
		res.out, err = readOut(job.Result)
	}
	return res, err
}

// skew is what tar says about each file when the clock of the container is a little behind.
var skew = regexp.MustCompile(`(?m)^tar: .*time ?stamp .* in the future\n?`)

// killed is the exit code of a command that ran out of time or memory.
const killed = 137

// before gives the outcome in the base, which every round and job shares. A command that was
// killed runs again the next time, because the machine may only have been busy.
func (r *runner) before(key string, run func() (outcome, error)) (outcome, error) {
	r.mu.Lock()
	o, ok := r.base[key]
	r.mu.Unlock()
	if ok {
		return o, nil
	}
	o, err := run()
	if err == nil && o.exit != killed {
		r.mu.Lock()
		r.base[key] = o
		r.mu.Unlock()
	}
	return o, err
}

// pair runs a command in the base and in the change at the same time. One that was killed runs once
// more when both have ended, so that it is alone among the checks of the job.
func (r *runner) pair(ctx context.Context, in ports.CheckIn, key, base, tree string, c shell) (was, now outcome, err error) {
	inBase := func() (outcome, error) {
		return r.before(key, func() (outcome, error) { return r.run(ctx, in, base, c) })
	}
	inTree := func() (outcome, error) { return r.run(ctx, in, tree, c) }
	var wg sync.WaitGroup
	var errBase, errNow error
	wg.Go(func() { was, errBase = inBase() })
	wg.Go(func() { now, errNow = inTree() })
	wg.Wait()
	if err := errors.Join(errBase, errNow); err != nil {
		return was, now, err
	}
	if was, err = second(was, inBase); err != nil {
		return was, now, err
	}
	now, err = second(now, inTree)
	return was, now, err
}

// second gives a command that was killed one more run, because the machine may only have been busy.
func second(first outcome, run func() (outcome, error)) (outcome, error) {
	if first.exit != killed {
		return first, nil
	}
	o, err := run()
	o.again = true
	return o, err
}

// rerun says in a summary that a command needed a second run, and how that ended.
func (o outcome) rerun() string {
	switch {
	case !o.again:
		return ""
	case o.exit == killed:
		return ", memory or time ran out twice"
	}
	return ", it needed a second run because memory or time ran out in the first one"
}

// reruns says it for the command in the change and in the base.
func reruns(was, now outcome) string {
	s := now.rerun()
	if was.again {
		s += "; before the change" + strings.TrimPrefix(was.rerun(), ",")
	}
	return s
}

func copyPack(to string, pack fs.FS) error {
	return fs.WalkDir(pack, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, name), 0o700)
		}
		b, err := fs.ReadFile(pack, name)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, name), b, 0o600)
	})
}

// readOut takes the normal files that a check wrote, and follows no link.
func readOut(result string) (map[string][]byte, error) {
	root, err := os.OpenRoot(result)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	list, err := fs.ReadDir(root.FS(), path.Join(runDir, "out"))
	if err != nil {
		return nil, fmt.Errorf("the check removed its output folder: %w", err)
	}
	out, total := map[string][]byte{}, int64(0)
	for _, d := range list {
		info, err := d.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if total += info.Size(); total > maxOut {
			return nil, errors.New("the check wrote too much output")
		}
		f, err := root.Open(path.Join(runDir, "out", d.Name()))
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		out[d.Name()] = b
	}
	return out, nil
}

var escape = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)?|.)`)

// clean makes output of untrusted code readable text: no terminal codes, no invisible or
// reordering characters, and not more than maxLog bytes from its end.
func clean(s string) string { return strings.TrimSpace(end(readable(s), maxLog)) }

// end is the last part of s with at most size bytes and a sign for what is missing.
func end(s string, size int) string {
	if len(s) > size {
		return "[...]\n" + strings.ToValidUTF8(s[len(s)-size:], "")
	}
	return s
}

// withFailed is clean for the output of a command. When the cut takes a line that names a failed test, all of
// these lines stand in front of the end, and both together are not longer than maxLog.
func withFailed(failed, s string) string {
	log := clean(s)
	if !slices.ContainsFunc(strings.Split(failed, "\n"), func(l string) bool { return !strings.Contains(log, strings.TrimSpace(l)) }) {
		return log
	}
	front := "Failed tests of the whole output:\n" + failed + "\n\n"
	return front + strings.TrimSpace(end(readable(s), maxLog-len(front)-len("[...]\n")))
}

// failedName finds the name in a line that wrap took for one of a failed test: of go test, unittest, pytest and TAP.
var failedName = regexp.MustCompile(`--- FAIL: (\S+)|^FAIL\s+(\S+)|^(?:FAIL|ERROR): (\S+) \(|^(?:FAILED|ERROR) (\S+)|^(\S+::.*?) FAILED|^\s*not ok \d+(?: -)? (.+)`)

// failedNames returns the names in such lines, each once and in its own line.
func failedNames(lines string) string {
	var out []string
	for _, l := range strings.Split(lines, "\n") {
		if m := failedName.FindStringSubmatch(l); m != nil {
			if name := strings.TrimSpace(strings.Join(m[1:], "")); name != "" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return strings.Join(out, "\n")
}

// readable takes out terminal codes and characters that nobody sees.
func readable(s string) string {
	s = escape.ReplaceAllString(strings.ToValidUTF8(s, "?"), "")
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return c
		case c < 0x20, c >= 0x7f && c < 0xa0, c >= 0x200b && c <= 0x200f, c >= 0x202a && c <= 0x202e, c >= 0x2060 && c <= 0x206f, c == 0xfeff, c >= 0xe0000 && c <= 0xe007f:
			return -1
		}
		return c
	}, s)
}

func short(names []string) string {
	const most = 5
	var b strings.Builder
	for i, n := range names {
		if i == most {
			fmt.Fprintf(&b, " and %d more", len(names)-most)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q", n)
	}
	return b.String()
}

// unpack reads the names that wrap packed. They come from untrusted code, so they have a limit.
func unpack(s string) string {
	z, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimSpace(s))))
	if err != nil {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(z, maxOut))
	if err != nil || len(b) == maxOut {
		return ""
	}
	return string(b)
}

var mark = regexp.MustCompile(`^(ok - |--- PASS: )|( \.\.\. ok| PASSED)$`)

// lost names a test that passed in every one of the earlier runs and not in this one. It is for
// runs whose exit code does not say it, and the count alone would take one more test for the one
// that is missing.
func lost(now outcome, earlier ...outcome) string {
	if now.passed > 0 && now.names == "" { // too many to compare
		return ""
	}
	gone := newLines([]byte(now.names), []byte(earlier[0].names))
	for _, o := range earlier[1:] {
		gone = slices.DeleteFunc(gone, func(l string) bool { return !slices.Contains(strings.Split(o.names, "\n"), l) })
	}
	if len(gone) > 0 {
		return strconv.Quote(mark.ReplaceAllString(strings.TrimSpace(gone[0]), ""))
	}
	return ""
}

// newLines returns the lines of now that before does not have, each as often as it is new.
func newLines(before, now []byte) []string {
	count := map[string]int{}
	for _, l := range strings.Split(string(before), "\n") {
		count[l]++
	}
	var out []string
	for _, l := range strings.Split(string(now), "\n") {
		if count[l]--; count[l] < 0 && strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func prefixed(prefix string, m map[string][]byte) map[string][]byte {
	out := map[string][]byte{}
	for k := range maps.Keys(m) {
		out[prefix+k] = m[k]
	}
	return out
}

func all(list []packs.Pack, get func(packs.Pack) []string) []string {
	out := slices.Clone(own)
	for _, p := range list {
		out = append(out, get(p)...)
	}
	return out
}
