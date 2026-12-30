package sandbox

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/model"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
	"github.com/itumor/proofmill/factory/quota"
)

// core is what every sandbox provider shares: the settings, the way out and the spending of each job.
type core struct {
	cfg  *config.Config
	data string
	set  settings

	mu    sync.Mutex
	spent map[string]float64 // USD of each job, so that repair rounds share one limit

	claimed sync.Mutex
	owner   string // of the claim, once there is one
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
		if h == "" || h == "*" || strings.HasPrefix(h, "*") && !strings.HasPrefix(h, "*.") || strings.ContainsAny(h, "/@ ") || strings.LastIndexByte(h, '*') > 0 || !port(h) {
			return nil, fmt.Errorf("allow_hosts takes host, *.host or host:port, not %q", h)
		}
	}
	if c.set.ProxyImage == "" {
		c.set.ProxyImage = cmp.Or(os.Getenv("PROOFMILL_IMAGE"), "proofmill:latest") // Compose sets it
	}
	if c.set.Network == "" {
		c.set.Network = "bridge"
	}
	if c.set.Namespace == "" {
		c.set.Namespace = "default"
	}
	return c, nil
}

// port says whether what follows the name is a port, or nothing.
func port(host string) bool {
	_, p, found := strings.Cut(host, ":")
	n, err := strconv.ParseUint(p, 10, 16)
	return !found || err == nil && n > 0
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
		up, err := model.Upstream(c.cfg, cmp.Or(r.ModelRole, r.Role))
		if err != nil {
			return nil, err
		}
		if up != nil {
			c.mu.Lock()
			up.LimitUSD = max(r.Limits.USD-contract.Amount(c.spent[r.Ticket.Key]), 0)
			c.mu.Unlock()
			if err := pauses.choose(up); err != nil {
				return nil, err
			}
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
// calls stop when the job reached its limit. When the proxy ends without its last event, calls may
// be missing, so the whole limit counts as spent. book is the meter of the whole run, which also
// knows the other roles and the other runs of the day. yes lets the next call go, if the job may go on.
// heard gets every event at once.
func (c *core) watch(job string, events io.Reader, most float64, ready chan<- struct{}, stop func(error), book func(string, contract.Usage) error, yes func(), heard ...func(proxy.Event)) spending {
	var used contract.Usage
	refused, limited, over := "", false, false
	end := stop
	stop = func(err error) { over = true; end(err) }
	add := func(model string, u contract.Usage) {
		used = used.Add(u)
		c.mu.Lock()
		c.spent[job] += u.USD
		c.mu.Unlock()
		if err := book(model, u); err != nil {
			stop(err)
		}
	}
	ended := false
	s := bufio.NewScanner(events)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		var e proxy.Event
		if json.Unmarshal(s.Bytes(), &e) != nil {
			continue
		}
		for _, hear := range heard {
			hear(e)
		}
		switch e.Type {
		case "ready":
			if ready != nil {
				close(ready)
				ready = nil
			}
		case "ask":
			yes()
		case "refused":
			refused, limited = e.Text, false
		case "paused": // comes behind the refusal, or before the call of the next model
			limited = true
		case "usage":
			refused, limited = "", false // the model works again
			add(e.Model, contract.Usage{InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, USD: e.USD, Measured: e.Measured})
		case "quota":
			for _, l := range e.Quota {
				if err := quota.Save(c.data, l); err != nil {
					fmt.Fprintln(os.Stderr, "the limits of the provider are not kept:", err)
				}
			}
		case "limit":
			stop(errors.New(e.Text))
		case "end":
			ended = true
		}
	}
	if !ended && ready == nil {
		stop(errors.New("the proxy of the sandbox broke"))
		io.Copy(io.Discard, events) // or the proxy could never end
		if rest := most - used.USD; math.IsInf(rest, 1) {
			add("", contract.Usage{}) // nobody knows how much, and the meter stops the run when another limit counts
		} else if rest > 0 {
			add("", contract.Usage{USD: rest})
		}
	}
	return spending{usage: used, refused: refused, limited: limited && !over}
}

// claims holds the data folders of this process. The planner, the worker and the reviewer of one job
// each have a sandbox provider of their own, and all of them belong to the same router.
var claims = struct {
	sync.Mutex
	of map[string]*claim
}{of: map[string]*claim{}}

type claim struct {
	sync.Mutex
	lock  *os.File
	owner string // empty until nothing of an earlier process is left
}

// claim makes this process the only one that starts sandboxes for the data folder. What an earlier
// process left behind belongs to nobody then, and reap may remove it.
func (c *core) claim(reap func(owner string) error) error {
	if c == nil || c.data == "" {
		return nil
	}
	c.claimed.Lock()
	defer c.claimed.Unlock()
	if c.owner != "" {
		return nil
	}
	data, err := filepath.Abs(c.data)
	if err != nil {
		return err
	}
	claims.Lock()
	mine := claims.of[data]
	if mine == nil {
		mine = &claim{}
		claims.of[data] = mine
	}
	claims.Unlock()
	mine.Lock()
	defer mine.Unlock()
	if mine.owner == "" {
		if err := mine.take(data, reap); err != nil {
			return err
		}
	}
	c.owner = mine.owner
	return nil
}

func (m *claim) take(data string, reap func(owner string) error) error {
	if m.lock == nil {
		if err := os.MkdirAll(data, 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(data, "sandbox.owner"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			f.Close()
			return errors.New("another router works with this data folder")
		}
		m.lock = f
	}
	b, err := io.ReadAll(io.NewSectionReader(m.lock, 0, 64))
	if err != nil {
		return err
	}
	// The name holds the number of this file, so that a copy of the folder gets a name of its own and
	// does not remove what runs for the original.
	info, err := m.lock.Stat()
	if err != nil {
		return err
	}
	file := ""
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		file = fmt.Sprintf("-%x", s.Ino)
	}
	owner := strings.TrimSpace(string(b))
	if owner == "" || !strings.HasSuffix(owner, file) {
		if owner != "" && !strings.Contains(owner, "-") { // an earlier release wrote it
			if err := reap(owner); err != nil {
				return err
			}
		}
		owner = randomID() + file
		if err := m.lock.Truncate(0); err != nil {
			return err
		}
		if _, err := m.lock.WriteAt([]byte(owner), 0); err != nil {
			return err
		}
	}
	if err := reap(owner); err != nil { // the next run tries again
		return err
	}
	m.owner = owner
	return nil
}

// release gives the data folders back at the end of a run. The web panel goes on living after the run
// that it started, and the next run may be another process.
func release() {
	claims.Lock()
	defer claims.Unlock()
	for data, c := range claims.of {
		c.Lock()
		if c.lock != nil {
			c.lock.Close()
		}
		c.Unlock()
		delete(claims.of, data)
	}
}

func init() { ports.AfterRun = append(ports.AfterRun, release) }

// apart gives a command a process group of its own. Ctrl-C in a terminal goes to the whole group of
// the router, and a command that dies of it can neither clean up nor report what was spent.
func apart(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

func randomID() string { b := make([]byte, 8); rand.Read(b); return hex.EncodeToString(b) }

// cause returns why ctx ended, when somebody gave a reason.
func cause(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil && err != ctx.Err() {
		return err
	}
	return nil
}
