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
	"sync"
	"time"

	"github.com/sortie-ai/sortie/factory/command"
)

// Ports of the proxy inside its container.
const (
	OutboundPort = "8080"
	ModelPort    = "8081"
)

// Config is the one line that the router writes to the proxy. It holds the key, so it travels on
// standard input and never in an argument, a variable or a file.
type Config struct {
	Allow   []string       `json:"allow,omitempty"`
	Private []netip.Prefix `json:"private,omitempty"`
	Model   *Upstream      `json:"model,omitempty"`
}

func init() {
	command.All["proxy"] = command.Command{Help: "way out of a sandbox; the router starts it", Run: func(ctx context.Context, _ command.Env, _ []string) error {
		return Serve(ctx, os.Stdin, os.Stdout, "")
	}}
}

// Serve reads one Config from in, writes events to out and ends when in closes: the router is gone then.
func Serve(ctx context.Context, in io.Reader, out io.Writer, host string) error {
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
	go func() { io.Copy(io.Discard, r); cancel() }()

	var mu sync.Mutex
	report := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(e)
		out.Write(append(b, '\n'))
	}
	servers := map[string]http.Handler{}
	if len(c.Allow) > 0 {
		servers[OutboundPort] = &Outbound{Allow: c.Allow, Private: c.Private}
	}
	if c.Model != nil {
		m, err := NewModel(*c.Model, report)
		if err != nil {
			return err
		}
		servers[ModelPort] = m
	}
	failed := make(chan error, len(servers))
	for port, h := range servers {
		l, err := net.Listen("tcp", net.JoinHostPort(host, port))
		if err != nil {
			return fmt.Errorf("proxy: %w", err)
		}
		s := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10}
		defer s.Close()
		go func() { failed <- s.Serve(l) }()
	}
	report(Event{Type: "ready"})
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}
