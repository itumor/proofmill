// Package patch turns a worker's files into a patch and decides whether it may leave the router.
package patch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
	"unicode"

	proofmill "github.com/itumor/proofmill"
)

const (
	MaxFiles = 100
	MaxBytes = 1 << 20
)

// Git runs git in dir without any configuration, hook or credential of this machine.
func Git(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "protocol.ext.allow=never", "-c", "gc.auto=0"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// A helper of git talks to the server. It has to end with git, or a stopped job waits for the server.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		// A server that works sends a sign of life every few seconds. One that is silent for five minutes is away.
		"GIT_HTTP_LOW_SPEED_LIMIT=1", "GIT_HTTP_LOW_SPEED_TIME=300",
		// Without a name git asks the DNS for the one of this machine, also for a reset, and waits five
		// seconds for it where there is no network.
		"GIT_AUTHOR_NAME=" + proofmill.Name, "GIT_AUTHOR_EMAIL=proofmill@localhost",
		"GIT_COMMITTER_NAME=" + proofmill.Name, "GIT_COMMITTER_EMAIL=proofmill@localhost"}, env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// Diff compares the files in tree with HEAD of clone. The router computes it, not the worker.
func Diff(ctx context.Context, clone, tree string) ([]byte, error) {
	index := filepath.Join(tree, "..", "index")
	env := []string{"GIT_DIR=" + filepath.Join(clone, ".git"), "GIT_WORK_TREE=" + tree, "GIT_INDEX_FILE=" + index}
	if _, err := Git(ctx, tree, env, nil, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := Git(ctx, tree, env, nil, "add", "-A"); err != nil {
		return nil, err
	}
	return Git(ctx, tree, env, nil, "diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "HEAD")
}

// Text is the staged change of clone as text, also where git or an attribute of the repo says
// "binary". Diff keeps such files as they are, but nobody can read them in it.
func Text(ctx context.Context, clone string, args ...string) ([]byte, error) {
	args = append([]string{"diff", "--cached", "--text", "--no-renames", "--no-ext-diff", "--no-textconv"}, args...)
	return Git(ctx, clone, nil, nil, append(args, "HEAD")...)
}

func Sum(p []byte) string {
	h := sha256.Sum256(p)
	return hex.EncodeToString(h[:])
}

var secrets = map[string]*regexp.Regexp{
	"AWS key":            regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	"GitHub token":       regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`),
	"GitLab token":       regexp.MustCompile(`\bgl[a-z]{2,5}-[A-Za-z0-9_-]{20,}`),
	"Slack token":        regexp.MustCompile(`\bxox[abeprs]-[A-Za-z0-9-]{10,}`),
	"model provider key": regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{24,}`),
	"Google key":         regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`),
	"private key":        regexp.MustCompile(`-----BEGIN ([A-Z]+ )*PRIVATE KEY-----`),
	"signed token":       regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
}

// named are the ends of the names that a password or a token has, also with a word before it.
const named = `(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key)`

var (
	assigned = regexp.MustCompile(`(?i)` + named + `["']?\s*(:=|[:=])\s*["'][^"'\s$<{]{16,}["']`)

	// reference is an assigned value that only names a variable, such as "env:SHOP_API_TOKEN", up to
	// the end of the value. The name is made of short words in capitals, because a token can be one
	// long word of capitals and digits too.
	reference = regexp.MustCompile(`(?m)((?i:` + named + `)["']?[ \t]*(?::=|[:=])[ \t]*)["']env:[A-Z]{1,15}[0-9]?(?:_(?:[A-Z]{1,15}[0-9]?|[0-9]{1,2}))+["']([ \t\r]*(?:[,;)}\]#\x60]|//|$))`)

	word = regexp.MustCompile(`[A-Za-z0-9+/_=-]{16,}`)

	// variable is a line of a shell or of an env file, which needs no quotes. The value is no path, no
	// address, no reference such as env:NAME and no other variable.
	variable = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?[A-Z0-9_]*(?i:` + named + `)=([A-Za-z0-9+_=.-][A-Za-z0-9+/_=.!@#%^&*-]{15,})[ \t\r]*(?:#.*)?$`)
)

// assigns reports whether b gives a password or a token a value of its own. A reference to a variable
// passes, but only when nothing else on its line looks like a token.
func assigns(b []byte) bool {
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !reference.Match(line) {
			continue
		}
		for _, w := range word.FindAll(reference.ReplaceAll(line, []byte("$1$2")), -1) {
			if bytes.ContainsAny(w, "0123456789") && bytes.ContainsFunc(w, unicode.IsLetter) {
				return true
			}
		}
	}
	for _, m := range variable.FindAllSubmatch(b, -1) { // words alone are a name or an example
		if bytes.ContainsAny(m[1], "0123456789") && bytes.ContainsFunc(m[1], unicode.IsLetter) {
			return true
		}
	}
	return assigned.Match(reference.ReplaceAll(b, []byte("$1$2")))
}

// FindSecret names the kind of secret found in b, or returns "". known holds the router's own secrets.
// ponytail: fixed patterns, a second net behind gitleaks, which looks at everything that is sent. See the package outgoing.
func FindSecret(b []byte, known []string) string {
	for _, k := range known {
		if k != "" && bytes.Contains(b, []byte(k)) {
			return ownSecret
		}
	}
	for kind, re := range secrets {
		if re.Match(b) {
			return kind
		}
	}
	if assigns(b) {
		return "password or token"
	}
	return ""
}

// Hide makes a text fit for a log. It takes the known secrets out, and nothing of the text stays when it
// holds one that only its form gives away.
func Hide(text string, known []string) string {
	known = slices.Clone(known)
	slices.SortFunc(known, func(a, b string) int { return len(b) - len(a) }) // one can be a part of another
	for _, k := range known {
		if k != "" {
			text = strings.ReplaceAll(text, k, "[secret]")
		}
	}
	if kind := FindSecret([]byte(text), nil); kind != "" {
		return "[text withheld: it contains a " + kind + "]"
	}
	return text
}

// inScope accepts an exact path, a folder written with a trailing slash, or a path.Match pattern.
func inScope(file string, scope []string) bool {
	for _, s := range scope {
		if s == file || (len(s) > 1 && strings.HasSuffix(s, "/") && strings.HasPrefix(file, s)) {
			return true
		}
		if ok, _ := path.Match(s, file); ok {
			return true
		}
	}
	return false
}

// classes derives protected classes from paths, so that a plan cannot call a CI change "docs".
var classes = []struct {
	class string
	match *regexp.Regexp
}{
	{"ci_config", regexp.MustCompile(`(?i)^(\.github/(workflows|actions)/|\.gitea/|\.forgejo/|\.circleci/|\.gitlab-ci|\.gitlab/ci|jenkinsfile|azure-pipelines|atlantis\.yaml)`)},
	{"factory_policy", regexp.MustCompile(`(?i)(^|/)(factory\.ya?ml|\.proofmill/|codeowners$|\.gitleaks\.toml$|\.gitleaksignore$)`)},
}

// Class returns the protected class of the first file that has one, or "".
func Class(files []string) string {
	for _, f := range files {
		for _, c := range classes {
			if c.match.MatchString(f) {
				return c.class
			}
		}
	}
	return ""
}

// SecretError says that the change holds a secret, and where. It never holds the secret itself.
type SecretError struct {
	Text string
	Own  bool // a credential of this factory, which a writer cannot have by accident
}

func (e SecretError) Error() string { return e.Text }

const ownSecret = "credential of the router"

// hunk is the head of a part of a diff, with the first new line and how many there are.
var hunk = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// Apply stages p on the clean clone and checks the result, not the text of the patch.
// It returns the changed files. An error that begins with "refused: " is the fault of the patch.
func Apply(ctx context.Context, clone string, p []byte, scope, known []string) ([]string, error) {
	if len(p) == 0 {
		return nil, fmt.Errorf("refused: the worker changed nothing")
	}
	if len(p) > MaxBytes {
		return nil, fmt.Errorf("refused: the patch has %d bytes, the limit is %d", len(p), MaxBytes)
	}
	if _, err := Git(ctx, clone, nil, p, "apply", "--index", "--binary", "--whitespace=nowarn", "-"); err != nil {
		// A patch that fits, when nothing has to be written, is not to blame. The disk may be full.
		if _, bad := Git(ctx, clone, nil, p, "apply", "--check", "--cached", "--binary", "--whitespace=nowarn", "-"); bad == nil || ctx.Err() != nil {
			return nil, fmt.Errorf("cannot apply the patch: %w", err)
		}
		return nil, fmt.Errorf("refused: %w", err)
	}
	raw, err := Git(ctx, clone, nil, nil, "diff", "--cached", "--raw", "-z", "--no-renames", "HEAD")
	if err != nil {
		return nil, err
	}
	var files []string
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		file, modes := fields[i+1], strings.Fields(fields[i])
		if len(modes) < 5 {
			return nil, fmt.Errorf("refused: cannot read the change list")
		}
		if m := modes[1]; m == "120000" || m == "160000" {
			return nil, fmt.Errorf("refused: %q is a symbolic link or a submodule", file)
		}
		if !inScope(file, scope) {
			return nil, fmt.Errorf("refused: %q is outside the plan", file)
		}
		if kind := FindSecret([]byte(file), known); kind != "" {
			return nil, SecretError{"refused: a file name contains a " + kind, kind == ownSecret}
		}
		files = append(files, file)
	}
	if len(files) > MaxFiles {
		return nil, fmt.Errorf("refused: %d files changed, the limit is %d", len(files), MaxFiles)
	}
	text, err := Text(ctx, clone, "-U0")
	if err != nil {
		return nil, err
	}
	file, at, left, found := "", 0, 0, error(nil)
	for _, line := range bytes.Split(text, []byte("\n")) { // without zero bytes, UTF-16 reads like ASCII
		if m := hunk.FindSubmatch(line); m != nil {
			at, _ = strconv.Atoi(string(m[1]))
			if left = 1; len(m[2]) > 0 {
				left, _ = strconv.Atoi(string(m[2]))
			}
		}
		if !bytes.HasPrefix(line, []byte("+")) {
			continue
		}
		if kind := FindSecret(bytes.ReplaceAll(line[1:], []byte{0}, nil), known); kind != "" && (found == nil || kind == ownSecret) {
			where := "" // never print the line
			if file != "" && left > 0 {
				where = fmt.Sprintf(" (%s, line %d)", file, at)
			}
			found = SecretError{"refused: the patch adds a " + kind + where, kind == ownSecret}
			if kind == ownSecret {
				break
			}
		}
		if left > 0 {
			at, left = at+1, left-1
		} else if name, ok := bytes.CutPrefix(line, []byte("+++ b/")); ok {
			file = string(name) // the names were looked at above
		}
	}
	if found != nil {
		return nil, found
	}
	slices.Sort(files)
	return files, nil
}
