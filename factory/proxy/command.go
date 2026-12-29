package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/command"
)

// Ports of the proxy inside its container.
const (
	OutboundPort = "8080"
	ModelPort    = "8081"
)

// Config is the one line that the router writes to the proxy. It holds the key, so it travels on
// standard input and never in an argument, a variable or a file.
type Config struct {
	// Listen picks the interface: only the sandbox's own network may use the proxy. Empty: all.
	Listen  netip.Prefix   `json:"listen,omitzero"`
	Allow   []string       `json:"allow,omitempty"`
	Private []netip.Prefix `json:"private,omitempty"`
	Model   *Upstream      `json:"model,omitempty"`
	// Ask: the router answers each "ask" event with one line, or not at all when the job has to stop.
	// Only it knows the other jobs of the day, and it needs a while to remove a worker.
	Ask bool `json:"ask,omitempty"`
}

func init() {
	command.All["proxy"] = command.Command{Help: "way out of a sandbox; the router starts it", Run: func(ctx context.Context, _ command.Env, args []string) error {
		if len(args) > 0 && args[0] == "guard" {
			return guard(ctx, args[1:])
		}
		return Serve(ctx, os.Stdin, os.Stdout)
	}}
}

// grace is the time that open model calls get at the end, so that their cost is still counted.
const grace = 10 * time.Second

var listen = net.Listen // tests replace it

// Serve reads one Config from in, writes events to out and ends when in closes: the job is over or
// the router is gone then.
func Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := bufio.NewReader(in)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return errors.New("proxy: no config on standard input")
	}
	var c Config
	if err := json.Unmarshal(line, &c); err != nil {
		return errors.New("proxy: the config is not valid") // the error text could hold a part of the key
	}
	yes := make(chan struct{}, 8) // as many as there are slots for calls
	go func() {
		defer cancel()
		for {
			if _, err := r.ReadBytes('\n'); err != nil {
				return
			}
			select {
			case yes <- struct{}{}:
			default: // nobody asked
			}
		}
	}()

	var mu sync.Mutex
	report := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if len(e.Text) > 500 { // the worker may have written it, and the router reads lines
			e.Text = strings.ToValidUTF8(e.Text[:500], "") + "..."
		}
		b, _ := json.Marshal(e)
		out.Write(append(b, '\n'))
	}
	host, err := address(c.Listen)
	if err != nil {
		return err
	}
	servers := map[string]http.Handler{}
	var running []*http.Server
	var model *Model
	if len(c.Allow) > 0 {
		servers[OutboundPort] = &Outbound{Allow: c.Allow, Private: c.Private}
	}
	if c.Model != nil {
		if model, err = NewModel(*c.Model, report); err != nil {
			return err
		}
		if c.Ask {
			model.may = func() bool {
				report(Event{Type: "ask"}) // behind the usage of all earlier calls, so the router has booked them
				select {
				case <-yes:
					return true
				case <-ctx.Done():
					return false
				}
			}
		}
		servers[ModelPort] = model
	}
	failed := make(chan error, len(servers))
	for port, h := range servers {
		l, err := listen("tcp", net.JoinHostPort(host, port))
		if err != nil {
			return fmt.Errorf("proxy: %w", err)
		}
		s := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10}
		defer s.Close()
		running = append(running, s)
		go func() { failed <- s.Serve(l) }()
	}
	report(Event{Type: "ready"})
	select {
	case <-ctx.Done():
		end, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		for _, s := range running {
			s.Shutdown(end)
		}
		if model != nil {
			model.close()
		}
		report(Event{Type: "end"}) // without it the router knows that calls may be missing
		return nil
	case err := <-failed:
		return err
	}
}

// address returns the address of this container inside p.
func address(p netip.Prefix) (string, error) {
	if !p.IsValid() {
		return "", nil
	}
	list, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	for _, a := range list {
		if own, err := netip.ParsePrefix(a.String()); err == nil && p.Contains(own.Addr()) {
			return own.Addr().String(), nil
		}
	}
	return "", errors.New("proxy: not connected to the network of the sandbox")
}
