// Package provider calls external providers: `<command> <verb>`, one JSON document in, one out.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sortie-ai/sortie/internal/factory/contract"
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

// Call runs one verb. Both documents are validated against the port's contract. The provider
// gets PATH and HOME only, so the router's credentials do not reach it.
func Call(ctx context.Context, argv []string, port, verb, key string, timeout time.Duration, in, out any) error {
	if err := contract.Validate(port, verb+".in", in); err != nil {
		return fmt.Errorf("refusing to send: %w", err)
	}
	body, err := json.Marshal(request{"proofmill/" + port + "/v1", verb, key, timeout.Milliseconds(), in, nil})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:len(argv):len(argv)], verb)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so that a timeout also stops its children
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(body)
	stdout, stderr := &Tail{Max: maxOutput}, &Tail{Max: 4 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("provider %s %s: %w", argv[0], verb, ctx.Err())
	case errors.As(err, &exit) && exit.ExitCode() == 10:
		return ErrRetry
	case err != nil:
		return fmt.Errorf("provider %s %s failed: %w: %s", argv[0], verb, err, stderr.String())
	case stdout.Cut:
		return fmt.Errorf("provider %s %s wrote more than %d bytes", argv[0], verb, maxOutput)
	}
	var resp struct {
		Output json.RawMessage `json:"output"`
	}
	dec := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	if err := dec.Decode(&resp); err != nil || resp.Output == nil {
		return fmt.Errorf("provider %s %s did not write a valid response", argv[0], verb)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("provider %s %s wrote more than one document", argv[0], verb)
	}
	if err := contract.Validate(port, verb+".out", resp.Output); err != nil {
		return fmt.Errorf("provider %s %s broke the contract: %w", argv[0], verb, err)
	}
	return json.Unmarshal(resp.Output, out)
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
