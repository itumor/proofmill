// Package provider calls external providers: `<command> <verb>`, one JSON document in, one out.
package provider

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scratch"
)

// ErrRetry is returned when the provider exits with 10.
var ErrRetry = errors.New("provider asks to try again")

const maxOutput = 64 << 20

type request struct {
	Contract       string         `json:"contract"`
	Verb           string         `json:"verb"`
	IdempotencyKey string         `json:"idempotency_key"`
	TimeoutMS      int64          `json:"timeout_ms"`
	Input          any            `json:"input"`
	Settings       map[string]any `json:"settings,omitempty"`
}

// Program is an external provider: a command, and the only variables it may see.
type Program struct {
	Argv     []string
	Env      []string       // NAME=value, from the config's `env` block
	Settings map[string]any // the feature's block, without `env`
	Dir      string         // working folder; empty: the one of the router
	Timeout  time.Duration  // of one call
	Total    time.Duration  // of one job: start, status until it ends
	Poll     time.Duration
	secrets  []string

	verb string // the kit sends this one in place of the real verb
}

// New reads the command and the settings of a configured provider "exec:<command>".
//
//	provider: exec:./my-check --fast    a path with a slash is relative to the config file
//	env: { SCANNER_TOKEN: env:MY_TOKEN } what the program may see, as secret references
//	call_timeout_s: 30
//	timeout_s: 600
func New(e ports.Env) (*Program, error) {
	if e.Settings["env"] != nil {
		n := 0
		names := (config.Feature{Settings: e.Settings}).Names()
		if e.Settings["roles"] != nil || e.Settings["programs"] != nil {
			names = e.Config.Choices()
		}
		for _, name := range names {
			if strings.HasPrefix(name, "exec:") {
				n++
			}
		}
		if n > 1 {
			return nil, errors.New("env would reach every external provider of this feature, so only one is allowed with it")
		}
	}
	p, err := Parse(e.Config.Dir, strings.TrimPrefix(e.Name, "exec:"), e.Settings)
	if err == nil {
		p.Dir = e.Config.Home(e.Name)
	}
	return p, err
}

// Parse makes a program from its command line and settings.
func Parse(dir, command string, settings map[string]any) (*Program, error) {
	dir, err := filepath.Abs(dir) // a relative one would turn ./x into x, which is searched in PATH
	if err != nil {
		return nil, err
	}
	p := &Program{Argv: strings.Fields(command), Dir: dir, Settings: map[string]any{}, Timeout: 30 * time.Second, Total: 10 * time.Minute, Poll: time.Second}
	if len(p.Argv) == 0 {
		return nil, errors.New("exec: needs a command")
	}
	for i, a := range p.Argv { // also "python3 ./check.py"
		if strings.HasPrefix(a, "./") || strings.HasPrefix(a, "../") {
			p.Argv[i] = filepath.Join(dir, a)
		}
	}
	for k, v := range settings {
		if k != "env" {
			p.Settings[k] = v
		}
	}
	for key, to := range map[string]*time.Duration{"call_timeout_s": &p.Timeout, "timeout_s": &p.Total} {
		if v, ok := settings[key]; ok {
			n, ok := v.(float64)
			if !ok || n <= 0 || n > 24*3600 {
				return nil, fmt.Errorf("%s must be a number of seconds", key)
			}
			*to = time.Duration(n * float64(time.Second))
		}
	}
	grants, ok := settings["env"].(map[string]any)
	if !ok && settings["env"] != nil {
		return nil, errors.New("env must map a variable to a secret reference")
	}
	for _, name := range slices.Sorted(maps.Keys(grants)) {
		ref, _ := grants[name].(string)
		if !validName.MatchString(name) || slices.Contains([]string{"PATH", "HOME"}, name) || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") {
			return nil, fmt.Errorf("env: %q cannot be set", name)
		}
		v, err := config.Secret(ref)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", name, err)
		}
		p.Env = append(p.Env, name+"="+v)
		p.secrets = append(p.secrets, v)
	}
	return p, nil
}

var validName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Key makes an idempotency key from what the call is about.
func Key(parts ...any) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

// Call runs one verb and tries again, with the same key, while the program asks for it.
func (p *Program) Call(ctx context.Context, port, verb, key string, in, out any) error {
	wait := 500 * time.Millisecond
	for try := 1; ; try++ {
		err := p.once(ctx, port, verb, key, in, out)
		if errors.Is(err, ErrRetry) && try == 5 {
			return fmt.Errorf("%w (exit code 10, %d tries)", err, try)
		}
		if !errors.Is(err, ErrRetry) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
			wait *= 2
		}
	}
}

// Job runs start, then status until the work ends. A timeout or a stopped job ends with cancel.
// done gets the last status document; its state is returned too.
func (p *Program) Job(ctx context.Context, port string, total time.Duration, in, done any) (string, error) {
	if total <= 0 || total > p.Total {
		total = p.Total
	}
	ctx, stop := context.WithTimeout(ctx, total)
	defer stop()
	key := Key(port, in, time.Now().UnixNano()) // a new job each time, the same key for each retry of it
	var h struct {
		Handle string `json:"handle"`
	}
	cancel := func(late context.Context, err error) error {
		var ignored json.RawMessage
		if e := p.Call(late, port, "cancel", key, h, &ignored); e != nil {
			return fmt.Errorf("%w; and it could not be cancelled: %w", err, e)
		}
		return err
	}
	if err := p.Call(ctx, port, "start", key, in, &h); err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			// The work may run already. The same key gives its handle back without a second start.
			late, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*p.Timeout)
			defer stop()
			if e := p.Call(late, port, "start", key, in, &h); e != nil {
				return "", fmt.Errorf("%w; it may still run, because it gave no handle to cancel it", err)
			}
			return "", cancel(late, err)
		}
		return "", err
	}
	for wait := p.Poll / 10; ; wait = min(wait*2, p.Poll) {
		var raw json.RawMessage
		err := p.Call(ctx, port, "status", key, h, &raw)
		var s struct {
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &s)
		}
		if err == nil && s.State == "running" {
			select {
			case <-time.After(wait):
				continue
			case <-ctx.Done():
				err = fmt.Errorf("provider %s: %w", p.Argv[0], ctx.Err())
			}
		}
		if err != nil {
			late, stop := context.WithTimeout(context.WithoutCancel(ctx), p.Timeout)
			defer stop()
			return "", cancel(late, err)
		}
		if s.State == "cancelled" {
			return s.State, fmt.Errorf("provider %s cancelled the work: %s", p.Argv[0], s.Error)
		}
		return s.State, json.Unmarshal(raw, done)
	}
}

// Call runs one verb of a program without settings or grants.
func Call(ctx context.Context, argv []string, port, verb, key string, timeout time.Duration, in, out any) error {
	return (&Program{Argv: argv, Timeout: timeout}).once(ctx, port, verb, key, in, out)
}

// once validates both documents against the port's contract. The program gets PATH, an empty HOME
// and its grants, so no login of the router reaches it by a variable or by a default path.
func (p *Program) once(ctx context.Context, port, verb, key string, in, out any) error {
	argv, timeout := p.Argv, p.Timeout
	if err := contract.Validate(port, verb+".in", in); err != nil {
		return fmt.Errorf("refusing to send: %w", err)
	}
	body, err := json.Marshal(request{"proofmill/" + port + "/v1", cmp.Or(p.verb, verb), key, timeout.Milliseconds(), in, p.Settings})
	if err != nil {
		return err
	}
	home, remove, err := scratch.Dir("proofmill-provider-")
	if err != nil {
		return err
	}
	defer remove()
	name, parent := strings.Join(argv, " "), ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:len(argv):len(argv)], cmp.Or(p.verb, verb))...)
	cmd.Dir = p.Dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, p.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so that a timeout also stops its children
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(body)
	stdout, stderr := &Tail{Max: maxOutput}, &Tail{Max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	stdout.Bytes() // it sets Cut
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil && parent.Err() == nil:
		return fmt.Errorf("provider %s %s did not end within %s, see call_timeout_s: %w", name, verb, timeout, ctx.Err())
	case ctx.Err() != nil:
		return fmt.Errorf("provider %s %s: %w", name, verb, ctx.Err())
	case errors.As(err, &exit) && exit.ExitCode() == 10:
		return fmt.Errorf("%s %s: %w: %s", name, verb, ErrRetry, p.reason(stderr))
	case errors.Is(err, exec.ErrWaitDelay): // it ended well, and work that it left behind holds an output open
	case err != nil:
		return fmt.Errorf("provider %s %s failed: %w: %s", name, verb, err, p.reason(stderr))
	case stdout.Cut:
		return fmt.Errorf("provider %s %s wrote more than %d bytes", name, verb, maxOutput)
	}
	var resp struct {
		Output  json.RawMessage `json:"output"`
		Message string          `json:"message"`
	}
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil || resp.Output == nil {
		head := p.clean(stdout.String())
		if len(head) > 200 {
			head = strings.ToValidUTF8(head[:200], "")
		}
		return fmt.Errorf("provider %s %s did not write a valid response: standard output must hold one JSON document {\"output\": {...}} and nothing else, it starts with %q", name, verb, head)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("provider %s %s wrote more than one document", name, verb)
	}
	if err := contract.Validate(port, verb+".out", resp.Output); err != nil {
		return fmt.Errorf("provider %s %s broke the contract: %w", name, verb, err)
	}
	var answer any
	if err := json.Unmarshal(resp.Output, &answer); err != nil {
		return err
	}
	for i := range p.secrets {
		one := Program{secrets: p.secrets[i : i+1]}
		if one.leaks(answer) {
			granted, _, _ := strings.Cut(p.Env[i], "=")
			return fmt.Errorf("provider %s %s wrote its secret %s into the answer", name, verb, granted)
		}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Output, out)
}

// leaks looks at decoded text, so an escape such as \u0061 hides nothing. It finds accidents: a
// program that wants to pass a secret on can always encode it.
func (p *Program) leaks(v any) bool {
	switch v := v.(type) {
	case string:
		return p.clean(v) != v
	case []any:
		return slices.ContainsFunc(v, p.leaks)
	case map[string]any:
		for k, x := range v {
			if p.leaks(k) || p.leaks(x) {
				return true
			}
		}
	}
	return false
}

// reason is the end of what a program wrote to standard error. The secrets go first, because a cut
// could leave half of one, which nobody recognizes.
func (p *Program) reason(stderr *Tail) string {
	s := p.clean(stderr.String())
	return strings.ToValidUTF8(s[max(0, len(s)-4<<10):], "")
}

// clean removes the granted secrets from text that ends up in a log.
func (p *Program) clean(s string) string {
	for _, v := range p.secrets {
		s = strings.ReplaceAll(s, v, "[secret]")
	}
	return s
}

// Tail is a writer that keeps the last Max bytes.
type Tail struct {
	Max int
	Cut bool
	buf []byte
}

func (t *Tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.Max {
		t.trim()
	}
	return len(p), nil
}

func (t *Tail) trim() {
	if len(t.buf) > t.Max {
		t.buf, t.Cut = append([]byte(nil), t.buf[len(t.buf)-t.Max:]...), true
	}
}

func (t *Tail) Bytes() []byte  { t.trim(); return t.buf }
func (t *Tail) String() string { return string(t.Bytes()) }

func lookPath(p *Program) (string, error) {
	if name := p.Argv[0]; strings.Contains(name, "/") {
		if !filepath.IsAbs(name) { // it runs in the folder of the config
			name = filepath.Join(p.Dir, name)
		}
		_, err := os.Stat(name)
		return name, err
	}
	return exec.LookPath(p.Argv[0])
}

// remote is the git address of a repo with the credential as a header, never in the address.
func remote(g gitRemote, repo string) (string, []string, []string) {
	basic := base64.StdEncoding.EncodeToString([]byte("proofmill:" + g.token))
	env := []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http." + g.url + "/.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false"}
	if g.ca != "" {
		env = append(env, "GIT_SSL_CAINFO="+g.ca)
	}
	return g.url + "/" + repo + ".git", env, []string{g.token, basic}
}
