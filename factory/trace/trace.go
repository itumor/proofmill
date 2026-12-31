// Package trace keeps what a role of a job does: its last steps while it works, and the transcript of
// its harness afterwards. Both come from a model run in a sandbox, so they are text to look at. The
// factory never runs them and decides nothing with them.
package trace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/quota"
)

const (
	// MaxTranscript is the size in bytes above which a transcript is thrown away.
	MaxTranscript = 16 << 20
	maxLine       = 1 << 20
	maxSteps      = 8
	maxText       = 160
)

var (
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	validID   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	parts     = regexp.MustCompile(`&&|\|\||[;|\n]`)
	program   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,39}$`)
)

// Live is what one job does now.
type Live struct {
	Role  string    `json:"role"`
	Since time.Time `json:"since"`
	Steps []Step    `json:"steps"` // the newest last
}

type Step struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Saved is a transcript in the data folder.
type Saved struct {
	Role string
	At   time.Time
}

type jobKey struct{}

type job struct {
	data, name string
	days       int
	record     func(action, job string, detail any) error

	mu      sync.Mutex
	secrets []string
	live    Live
	timer   *time.Timer
	over    bool
}

// Watch lets the providers of a job show and keep what its roles do. data is the data folder of the
// factory. With days 0 no transcript is kept. secrets are known ones, which patterns do not find.
// Call done when the job is over.
func Watch(ctx context.Context, data, name string, days int, secrets []string, record func(action, job string, detail any) error) (watched context.Context, done func()) {
	if data == "" || !validName.MatchString(name) {
		return ctx, func() {}
	}
	j := &job{data: data, name: name, days: days, record: record, secrets: slices.Clone(secrets)}
	os.Remove(liveFile(data, name)) // of a run that was killed
	return context.WithValue(ctx, jobKey{}, j), func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		j.over = true
		os.Remove(liveFile(data, name))
	}
}

type lastKey struct{}

// last holds the steps of one run of a role after its end.
type last struct {
	role string

	mu    sync.Mutex
	steps []Step
}

func (l *last) set(s []Step) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.steps = slices.Clone(s)
}

// Listen is for one run of role with the context that it returns. When the run is over, steps gives
// its last steps, the newest last, as cleaned and searched for secrets as the live ones. It gives none
// when the role did not start, and never those of another run or role.
func Listen(ctx context.Context, role string) (heard context.Context, steps func() []Step) {
	l := &last{role: role}
	return context.WithValue(ctx, lastKey{}, l), func() []Step {
		l.mu.Lock()
		defer l.mu.Unlock()
		return slices.Clone(l.steps)
	}
}

// Worker is one role at work. Each method also works when nobody watches the job.
type Worker struct {
	job  *job
	last *last // nil when nobody listens to this role
	role string
	line []byte
	skip bool // the rest of a line that is too long
}

// Begin says that role starts to work. Call End when it stops. A sandbox provider calls this in Run,
// with the context that it got. A role without a model has no name and leaves no trace.
func Begin(ctx context.Context, role string) *Worker {
	j, _ := ctx.Value(jobKey{}).(*job)
	if j == nil || !validName.MatchString(role) {
		return &Worker{}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.live = Live{Role: role, Since: time.Now().UTC()}
	j.show()
	l, _ := ctx.Value(lastKey{}).(*last)
	if l != nil && l.role != role {
		l = nil
	}
	if l != nil {
		l.set(nil)
	}
	return &Worker{job: j, last: l, role: role}
}

// End says that the role stopped.
func (w *Worker) End() {
	if w.job == nil {
		return
	}
	w.job.mu.Lock()
	defer w.job.mu.Unlock()
	if w.last != nil && w.job.live.Role == w.role { // a second End has nothing to add
		w.last.set(w.job.live.Steps)
	}
	w.job.live = Live{}
	os.Remove(liveFile(w.job.data, w.job.name))
}

// Wanted reports whether transcripts of the job in ctx are kept.
func Wanted(ctx context.Context) bool {
	j, _ := ctx.Value(jobKey{}).(*job)
	return j != nil && j.days > 0
}

// Wants reports whether a transcript would be kept.
func (w *Worker) Wants() bool { return w.job != nil && w.job.days > 0 }

// Hide names a secret that the worker can see. A step or transcript with it is not kept.
func (w *Worker) Hide(secrets ...string) {
	if w.job != nil {
		w.job.mu.Lock()
		w.job.secrets = append(w.job.secrets, secrets...)
		w.job.mu.Unlock()
	}
}

// Limit keeps what the provider of the model reported about one of its limits. No error of it stops a job.
func (w *Worker) Limit(l quota.Limit) {
	if w.job == nil {
		return
	}
	if err := quota.Save(w.job.data, l); err != nil {
		fmt.Fprintln(os.Stderr, "the limit of the provider is not kept:", err)
	}
}

// Write takes the output of the harness and shows the steps that are in it. It also keeps the limits
// of a subscription that are in it. It knows the form stream-json of Claude Code and passes over
// everything else.
func (w *Worker) Write(p []byte) (int, error) {
	n := len(p)
	if w.job == nil {
		return n, nil
	}
	for len(p) > 0 {
		part, rest, ended := bytes.Cut(p, []byte("\n"))
		if p = rest; !w.skip {
			w.line = append(w.line, part...)
			w.skip = len(w.line) > maxLine
		}
		if ended {
			if !w.skip {
				for _, s := range steps(w.line) {
					w.Step(s)
				}
				for _, l := range quota.LimitsFromClaudeCode(w.line, time.Now()) {
					w.Limit(l)
				}
			}
			w.line, w.skip = w.line[:0], false
		}
	}
	return n, nil
}

// Step shows one step. text comes from a model: it is searched for secrets, cleaned and cut short.
func (w *Worker) Step(text string) {
	if w.job == nil {
		return
	}
	j := w.job
	j.mu.Lock()
	defer j.mu.Unlock()
	plain := clean(text)
	for _, s := range []string{text, plain} { // a sign without a width may split a secret
		if kind := patch.FindSecret([]byte(s), j.secrets); kind != "" {
			plain = "[withheld: it contains a " + kind + "]"
			break
		}
	}
	if r := []rune(plain); len(r) > maxText {
		plain = string(r[:maxText]) + "..."
	}
	if plain == "" || j.live.Role != w.role {
		return
	}
	j.live.Steps = append(j.live.Steps, Step{time.Now().UTC(), plain})
	j.live.Steps = slices.Clone(j.live.Steps[max(0, len(j.live.Steps)-maxSteps):])
	if j.timer == nil { // one file for all steps of a moment
		j.timer = time.AfterFunc(300*time.Millisecond, func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			j.timer = nil
			j.show()
		})
	}
}

// show writes the live file. A page without it is no reason to stop a job.
func (j *job) show() {
	if j.over || j.live.Role == "" {
		return
	}
	b, err := json.Marshal(j.live)
	if err == nil {
		err = write(liveFile(j.data, j.name), b)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "the panel cannot show what the job does:", err)
	}
}

// Keep stores the transcript of the role: the JSON lines that Claude Code writes for one session. A
// later one of the same role takes its place. What cannot be kept is recorded with the reason, and no
// error of it stops a job.
func (w *Worker) Keep(r io.Reader) {
	if !w.Wants() {
		return
	}
	b, err := io.ReadAll(io.LimitReader(r, MaxTranscript+1))
	if err != nil {
		w.Drop("it cannot be read")
		return
	}
	j := w.job
	j.mu.Lock()
	secrets := slices.Clone(j.secrets)
	j.mu.Unlock()
	id, err := check(b, secrets)
	if err != nil {
		w.Drop(err.Error())
		return
	}
	// The record comes first: nothing lies in the folder that the log does not know.
	if err = j.record("transcript.kept", j.name, map[string]any{"role": w.role, "session": id, "bytes": len(b), "sha256": patch.Sum(b)}); err == nil {
		err = write(file(j.data, j.name, w.role), b)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "the transcript is not kept:", err)
	}
}

// Drop records why there is no transcript, although one was expected.
func (w *Worker) Drop(reason string) {
	if !w.Wants() {
		return
	}
	if err := w.job.record("transcript.dropped", w.job.name, map[string]any{"role": w.role, "reason": reason}); err != nil {
		fmt.Fprintln(os.Stderr, "the transcript is not kept:", err)
	}
}

// check returns the session of a transcript, or why it cannot be kept. It looks for secrets in the
// file and in the decoded text, so that no escape of JSON hides one.
func check(b []byte, secrets []string) (id string, err error) {
	if len(b) > MaxTranscript {
		return "", fmt.Errorf("it is larger than %d MB", MaxTranscript>>20)
	}
	var plain bytes.Buffer
	for line := range bytes.Lines(b) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var v map[string]any
		if json.Unmarshal(line, &v) != nil {
			return "", errors.New("it is no transcript of Claude Code")
		}
		if s, _ := v["sessionId"].(string); id == "" {
			id = s
		} else if s != "" && s != id {
			return "", errors.New("it holds more than one session")
		}
		spell(&plain, v)
	}
	if !validID.MatchString(id) {
		return "", errors.New("it is no transcript of Claude Code")
	}
	for _, text := range [][]byte{b, plain.Bytes()} {
		if kind := patch.FindSecret(text, secrets); kind != "" {
			return "", errors.New("it contains a " + kind)
		}
	}
	return id, nil
}

func spell(to *bytes.Buffer, v any) {
	switch v := v.(type) {
	case string:
		to.WriteString(v + "\n")
	case []any:
		for _, x := range v {
			spell(to, x)
		}
	case map[string]any:
		for _, x := range v {
			spell(to, x)
		}
	}
}

// steps says in plain words what one line of stream-json tells.
func steps(line []byte) (out []string) {
	var e struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "assistant" {
		return nil
	}
	for _, c := range e.Message.Content {
		in := func(key string) string { s, _ := c.Input[key].(string); return s }
		switch {
		case c.Type == "text" && strings.TrimSpace(c.Text) != "":
			out = append(out, "says: "+c.Text)
		case c.Type != "tool_use":
		case c.Name == "Read":
			out = append(out, "reads "+place(in("file_path")))
		case slices.Contains([]string{"Edit", "MultiEdit", "Write"}, c.Name):
			out = append(out, "changes "+place(in("file_path")))
		case c.Name == "NotebookEdit":
			out = append(out, "changes "+place(in("notebook_path")))
		case c.Name == "Bash":
			out = append(out, "runs "+tool(in("command")))
		case slices.Contains([]string{"Grep", "Glob", "LS"}, c.Name):
			out = append(out, "searches the files")
		case c.Name == "Task" || c.Name == "Agent":
			out = append(out, "starts a helper")
		default:
			out = append(out, "uses the tool "+c.Name)
		}
	}
	return out
}

func place(file string) string {
	if file == "" {
		return "a file"
	}
	if in, ok := strings.CutPrefix(file, "/work/src/"); ok {
		return in
	}
	return filepath.Base(file)
}

// tool names only the program, because the rest of a command line may hold anything.
func tool(line string) string {
	for _, part := range parts.Split(line, -1) {
		for _, word := range strings.Fields(part) {
			if strings.Contains(word, "=") {
				continue // a variable for the program
			}
			if word = filepath.Base(word); word != "cd" && program.MatchString(word) {
				return word
			}
			break
		}
	}
	return "a command"
}

// clean makes one line without a sign that changes how the text around it looks.
func clean(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, s)), " ")
}

func liveFile(data, name string) string { return filepath.Join(data, "live", name+".json") }

func file(data, name, role string) string {
	return filepath.Join(data, "transcripts", name, role+".jsonl")
}

// write puts a private file in its place in one step.
func write(name string, b []byte) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".part-*") // with mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Now returns what a job does, or ok false when no role works.
func Now(data, name string) (l Live, ok bool) {
	if !validName.MatchString(name) {
		return l, false
	}
	b, err := os.ReadFile(liveFile(data, name))
	return l, err == nil && json.Unmarshal(b, &l) == nil && l.Role != ""
}

// Stamp changes whenever Now says something new.
func Stamp(data, name string) string {
	if !validName.MatchString(name) {
		return ""
	}
	info, err := os.Stat(liveFile(data, name))
	if err != nil {
		return ""
	}
	return fmt.Sprint(info.ModTime().UnixNano(), info.Size())
}

// Transcripts lists what is kept of a job.
func Transcripts(data, name string) (out []Saved) {
	if !validName.MatchString(name) {
		return nil
	}
	list, _ := os.ReadDir(filepath.Join(data, "transcripts", name))
	for _, e := range list {
		role, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if info, err := e.Info(); err == nil && ok && info.Mode().IsRegular() && validName.MatchString(role) {
			out = append(out, Saved{role, info.ModTime()})
		}
	}
	return out
}

// Sweep removes transcripts that are older than days. With days 0 it removes all of them.
func Sweep(data string, days int) error {
	root := filepath.Join(data, "transcripts")
	jobs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	oldest := time.Now().AddDate(0, 0, -days)
	for _, j := range jobs {
		if !j.IsDir() {
			continue
		}
		for _, s := range Transcripts(data, j.Name()) {
			if days <= 0 || s.At.Before(oldest) {
				err = errors.Join(err, os.Remove(file(data, j.Name(), s.Role)))
			}
		}
		os.Remove(filepath.Join(root, j.Name())) // only when it is empty
	}
	return err
}

// load reads a transcript back, and only a plain file.
func load(data, name, role string) (id string, b []byte, err error) {
	if !validName.MatchString(name) || !validName.MatchString(role) {
		return "", nil, errors.New("this is no name of a job or a role")
	}
	where := file(data, name, role)
	info, err := os.Lstat(where)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxTranscript {
		return "", nil, fmt.Errorf("%s is no transcript", where)
	}
	f, err := os.Open(where)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	if b, err = io.ReadAll(bufio.NewReader(io.LimitReader(f, MaxTranscript+1))); err != nil {
		return "", nil, err
	}
	id, err = check(b, nil)
	return id, b, err
}
