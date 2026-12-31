package sandbox

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/provider"
	"github.com/itumor/proofmill/factory/proxy"
	"github.com/itumor/proofmill/factory/trace"
)

// exchange runs cmd, which runs script in the sandbox: files go in on standard input and come back
// on standard output.
func exchange(ctx context.Context, cancel func(), cmd *exec.Cmd, r ports.Run) (out ports.Outcome, err error) {
	log := &provider.Tail{Max: 64 << 10}
	seen := trace.Begin(ctx, r.Role)
	defer seen.End()
	last := &pulse{from: time.Now()}
	cmd.Stderr = io.MultiWriter(last, log, seen)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return out, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return out, err
	}
	if err := cmd.Start(); err != nil {
		return out, err
	}
	// Files on their way count as a sign of life too: before them the worker has not begun, and behind
	// them it has ended.
	stdout := io.TeeReader(output, last)
	silent := func() bool { return false }
	if r.Limits.QuietS > 0 {
		silent = last.guard(ctx, cancel, time.Duration(r.Limits.QuietS)*time.Second)
	}
	sent := make(chan error, 1)
	go func() {
		defer stdin.Close()
		sent <- feed(io.MultiWriter(stdin, last), r)
	}()
	var unpackErr error
	if r.Result != "" {
		unpackErr = unpack(stdout, r.Result)
	}
	if unpackErr != nil {
		cancel()
	} else if seen.Wants() {
		transcript(stdout, seen)
	}
	io.Copy(io.Discard, stdout)
	err = cmd.Wait()
	quiet := silent()
	sendErr := <-sent

	out.Log = log.String()
	var exit *exec.ExitError
	switch {
	case quiet:
		return out, fmt.Errorf("the worker printed nothing for %s", span(r.Limits.QuietS))
	case cause(ctx) != nil:
		return out, fmt.Errorf("stopped: %w", cause(ctx))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out, fmt.Errorf("stopped after %d seconds", r.Limits.TimeoutS)
	case ctx.Err() != nil && unpackErr == nil:
		return out, errors.New("the run was cancelled")
	case errors.As(err, &exit):
		out.ExitCode = exit.ExitCode()
	case err != nil && unpackErr == nil:
		return out, err
	}
	if out.ExitCode == 125 {
		return out, fmt.Errorf("sandbox did not start: %s", out.Log)
	}
	if unpackErr != nil {
		return out, unpackErr
	}
	return out, sendErr
}

// pulse remembers when something was last written to it.
type pulse struct {
	from time.Time
	last atomic.Int64 // the time since from
}

func (p *pulse) Write(b []byte) (int, error) {
	p.last.Store(int64(time.Since(p.from)))
	return len(b), nil
}

// guard calls cancel when nothing was written for the time limit. The function that it returns ends
// the guard and says whether it did that.
func (p *pulse) guard(ctx context.Context, cancel func(), limit time.Duration) (silent func() bool) {
	p.Write(nil)
	over, result := make(chan struct{}), make(chan bool, 1)
	go func() {
		for {
			left := limit - (time.Since(p.from) - time.Duration(p.last.Load()))
			if left <= 0 {
				stops := ctx.Err() == nil // or something else has ended the run already
				if stops {
					cancel()
				}
				result <- stops
				return
			}
			select {
			case <-time.After(left):
			case <-ctx.Done():
				result <- false
				return
			case <-over:
				result <- false
				return
			}
		}
	}()
	return func() bool { close(over); return <-result }
}

// span is a limit in words. The settings know only whole minutes.
func span(seconds int) string {
	if seconds%60 == 0 {
		return fmt.Sprintf("%d minutes", seconds/60)
	}
	return fmt.Sprintf("%d seconds", seconds)
}

// wanted is what the script in the sandbox gets to know about a transcript.
func wanted(ctx context.Context, r ports.Run) string {
	if r.Role != "" && trace.Wanted(ctx) {
		return "1"
	}
	return ""
}

// transcript reads the second archive. The worker wrote what is in it, so only one plain file with
// the right name counts. Nothing in it can make a job fail.
func transcript(r io.Reader, seen *trace.Worker) {
	var block [512]byte
	for block == [512]byte{} { // the end of the first archive is filled up with zeros
		if _, err := io.ReadFull(r, block[:]); err != nil {
			return // no second one: this harness leaves no transcript
		}
	}
	tr := tar.NewReader(io.MultiReader(bytes.NewReader(block[:]), r))
	h, err := tr.Next()
	switch {
	case err != nil:
		seen.Drop("it cannot be read")
	case h.Name != transcriptName || h.Typeflag != tar.TypeReg:
		seen.Drop("it is no plain file")
	case h.Size > trace.MaxTranscript:
		seen.Drop(fmt.Sprintf("it is larger than %d MB", trace.MaxTranscript>>20))
	default:
		seen.Keep(tr)
	}
}

// session is a running proxy.
type session struct {
	cmd   *exec.Cmd
	stdin io.Closer
	used  chan spending
}

// spending is what a proxy says at its end.
type spending struct {
	usage   contract.Usage
	refused string // why the last call to the model failed, or empty
	limited bool   // a usage limit is why, and nothing else stopped the run
	pause   *ports.Pause
}

// explain adds to a failure why the model did not answer. A harness often hides it.
func (s spending) explain(out ports.Outcome, err error) error {
	if s.pause != nil && (err != nil || out.ExitCode != 0) {
		if err == nil {
			err = fmt.Errorf("the worker ended with exit code %d", out.ExitCode)
		}
		return fmt.Errorf("%w; the last call to the model failed: %s; %w", err, s.refused, s.pause)
	}
	switch {
	case s.refused == "" || err == nil && out.ExitCode == 0:
		return err
	case err == nil:
		return fmt.Errorf("the worker ended with exit code %d; its last call to the model failed: %s", out.ExitCode, s.refused)
	}
	return fmt.Errorf("%w; the last call to the model failed: %s", err, s.refused)
}

// start runs the proxy with cmd and returns when it listens. The key goes to it through its
// standard input, so that no variable, argument or file of a container holds it.
func (c *core) start(ctx context.Context, cmd *exec.Cmd, way *proxy.Config, r ports.Run, stop func(error)) (*session, error) {
	way.Ask = way.Model != nil
	config, err := json.Marshal(way)
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	events, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	problem := &provider.Tail{Max: 4 << 10}
	cmd.Stderr = problem
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &session{cmd: cmd, stdin: stdin, used: make(chan spending, 1)}
	ready, ended := make(chan struct{}), make(chan struct{})
	go func() {
		most := 0.0 // what a proxy that died without a word may have spent
		book := func(string, contract.Usage) error { return nil }
		if m := way.Model; m != nil {
			free := m.Price == (proxy.Price{})
			if !free {
				most = float64(m.LimitUSD)
			}
			ctx := ctx
			if c.cfg != nil {
				ctx = audit.WithEffort(ctx, c.cfg.Efforts[cmp.Or(r.ModelRole, r.Role)])
			}
			book = func(model string, u contract.Usage) error {
				u.Measured = u.Measured || free // it costs nothing, also when its server counts no tokens
				if model == "" {                // the proxy broke, or a call was still open
					model = m.Model
				}
				return audit.Report(ctx, r.Role, model, u)
			}
		}
		yes := func() {
			if ctx.Err() == nil { // a limit ends ctx at once, the worker only when its container is gone
				io.WriteString(stdin, "yes\n")
			}
		}
		u := c.watch(r.Ticket.Key, events, most, ready, stop, book, yes, func(e proxy.Event) {
			if way.Model != nil {
				pauses.hear(way.Model, e)
			}
		})
		if u.limited && way.Model != nil {
			u.pause = pauses.soonest(way.Model)
		}
		close(ended)
		s.used <- u
	}()
	if _, err := stdin.Write(append(config, '\n')); err != nil {
		return s, errors.New("the proxy did not start")
	}
	select {
	case <-ready:
		return s, nil
	case <-ended:
		select {
		case <-ready: // it started and has ended already, and end tells how
			return s, nil
		default:
		}
		cmd.Wait() // problem is complete then
		s.cmd = nil
		return s, fmt.Errorf("the proxy did not start: %s", problem)
	case <-ctx.Done():
		select {
		case <-ready: // a limit was reached right after the start
			return s, nil
		default:
		}
		return s, errors.New("the proxy did not start in time")
	}
}

// end lets the proxy finish and report its open calls. kill stops it when that takes too long.
func (s *session) end(kill func()) (u spending) {
	if s == nil {
		return u
	}
	s.stdin.Close()
	select {
	case u = <-s.used:
	case <-time.After(20 * time.Second):
		kill()
		if s.cmd != nil {
			s.cmd.Process.Kill()
		}
		u = <-s.used
	}
	if s.cmd != nil {
		s.cmd.Wait()
	}
	return u
}
