package sandbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/model"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/factory/proxy"
)

// core is what every sandbox provider shares: the settings, the way out and the spending of each job.
type core struct {
	cfg  *config.Config
	data string
	set  settings

	mu    sync.Mutex
	spent map[string]float64 // USD of each job, so that repair rounds share one limit

	once  sync.Once
	lock  *os.File
	owner string
	err   error
}

// settings is the sandbox block of factory.yaml.
type settings struct {
	AllowHosts    []string       `json:"allow_hosts"`
	PrivateRanges []netip.Prefix `json:"private_ranges"` // company networks that allow_hosts may point to
	ProxyImage    string         `json:"proxy_image"`
	Network       string         `json:"network"` // Docker: the network that the proxy uses to get out
	Runtime       string         `json:"runtime"` // default or gvisor

	Namespace  string `json:"namespace"` // Kubernetes
	Context    string `json:"context"`
	Kubeconfig string `json:"kubeconfig"`
	PullSecret string `json:"pull_secret"`
}

func newCore(e ports.Env) (*core, error) {
	c := &core{cfg: e.Config, data: e.Data, spent: map[string]float64{}}
	b, err := json.Marshal(e.Settings)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &c.set); err != nil {
		return nil, fmt.Errorf("the sandbox settings are not valid: %w", err)
	}
	if c.set.Runtime != "" && c.set.Runtime != "default" && c.set.Runtime != "gvisor" {
		return nil, fmt.Errorf("no sandbox runtime %q", c.set.Runtime)
	}
	for _, h := range c.set.AllowHosts {
		if h == "" || h == "*" || strings.HasPrefix(h, "*") && !strings.HasPrefix(h, "*.") || strings.ContainsAny(h, "/@ ") || strings.LastIndexByte(h, '*') > 0 {
			return nil, fmt.Errorf("allow_hosts takes host, *.host or host:port, not %q", h)
		}
	}
	if c.set.ProxyImage == "" {
		c.set.ProxyImage = "proofmill:latest"
	}
	if c.set.Network == "" {
		c.set.Network = "bridge"
	}
	if c.set.Namespace == "" {
		c.set.Namespace = "default"
	}
	return c, nil
}

func (c *core) needsProxy() bool {
	return c != nil && (len(c.set.AllowHosts) > 0 || c.cfg != nil && len(c.cfg.Models) > 0)
}

// way returns what the proxy of a run has to open, or nil when the run needs no network.
func (c *core) way(r ports.Run) (*proxy.Config, error) {
	if c == nil {
		return nil, nil
	}
	p := &proxy.Config{Allow: c.set.AllowHosts, Private: c.set.PrivateRanges}
	if r.Role != "" {
		up, err := model.Upstream(c.cfg, r.Role)
		if err != nil {
			return nil, err
		}
		if up != nil {
			c.mu.Lock()
			up.LimitUSD = max(r.Limits.USD-c.spent[r.Ticket.Key], 0)
			c.mu.Unlock()
		}
		p.Model = up
	}
	if len(p.Allow) == 0 && p.Model == nil {
		return nil, nil
	}
	return p, nil
}

// variables tells the worker where its proxy is.
func variables(p *proxy.Config, host string) map[string]string {
	v := map[string]string{"HOME": "/tmp"}
	if p == nil {
		return v
	}
	if len(p.Allow) > 0 {
		out := "http://" + host + ":" + proxy.OutboundPort
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			v[k] = out
		}
		v["NO_PROXY"], v["no_proxy"] = host+",localhost,127.0.0.1", host+",localhost,127.0.0.1"
	}
	if p.Model != nil {
		v["PROOFMILL_MODEL_URL"] = "http://" + host + ":" + proxy.ModelPort
		v["PROOFMILL_MODEL"] = p.Model.Model
	}
	return v
}

// watch reads the events of a proxy. It closes ready after the first one, sums up the usage and
// calls stop when the job reached its limit.
func (c *core) watch(job string, events io.Reader, ready chan<- struct{}, stop func(error)) contract.Usage {
	var used contract.Usage
	s := bufio.NewScanner(events)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var e proxy.Event
		if json.Unmarshal(s.Bytes(), &e) != nil {
			continue
		}
		switch e.Type {
		case "ready":
			if ready != nil {
				close(ready)
				ready = nil
			}
		case "usage":
			used = used.Add(contract.Usage{InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, USD: e.USD, Measured: e.Measured})
			c.mu.Lock()
			c.spent[job] += e.USD
			c.mu.Unlock()
		case "limit":
			stop(errors.New(e.Text))
		}
	}
	return used
}

// claim makes this process the only one that starts sandboxes for the data folder. What an earlier
// process left behind belongs to nobody then, and reap may remove it.
func (c *core) claim(reap func(owner string) error) error {
	if c == nil || c.data == "" {
		return nil
	}
	c.once.Do(func() {
		if c.err = os.MkdirAll(c.data, 0o700); c.err != nil {
			return
		}
		if c.lock, c.err = os.OpenFile(filepath.Join(c.data, "sandbox.owner"), os.O_RDWR|os.O_CREATE, 0o600); c.err != nil {
			return
		}
		if syscall.Flock(int(c.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			c.err = errors.New("another router works with this data folder")
			return
		}
		b, err := io.ReadAll(io.LimitReader(c.lock, 64))
		if c.err = err; err != nil {
			return
		}
		if c.owner = strings.TrimSpace(string(b)); c.owner == "" {
			c.owner = randomID()
			if _, c.err = c.lock.WriteString(c.owner); c.err != nil {
				return
			}
		}
		c.err = reap(c.owner)
	})
	return c.err
}

func randomID() string { b := make([]byte, 8); rand.Read(b); return hex.EncodeToString(b) }

// cause returns why ctx ended, when somebody gave a reason.
func cause(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil && err != ctx.Err() {
		return err
	}
	return nil
}
