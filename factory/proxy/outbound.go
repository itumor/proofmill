// Package proxy is the only way out of a sandbox. It runs in its own container next to the worker:
// one port forwards to allowed hosts, the other one to the configured model server.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Outbound forwards HTTP and CONNECT to the hosts on the allow list and to nothing else.
type Outbound struct {
	// Allow holds "host", "*.host" or either with ":port". Without a port, 80 and 443 are open.
	Allow []string
	// Private holds address ranges inside the company that an allowed name may point to.
	Private []netip.Prefix

	lookup func(ctx context.Context, host string) ([]netip.Addr, error) // tests replace it
}

// never holds addresses that no setting opens: cloud metadata, link-local, and the IPv6 forms that
// hide an IPv4 address.
var never = prefixes("169.254.0.0/16", "fe80::/10", "fec0::/10", "100.100.100.200/32", "168.63.129.16/32", "192.0.0.192/32",
	"fd00:ec2::/32", "fd20:ce::/32", "fd00:c1::/32", "fd00:42::/32",
	"64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32", "::/96", "::ffff:0:0:0/96")

// internal holds everything else that is not the public internet, beyond what netip knows.
var internal = prefixes("0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32", "100::/64")

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func inside(list []netip.Prefix, a netip.Addr) bool {
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// reachable decides about the address itself, so that an allowed name cannot point inside.
func (o *Outbound) reachable(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || inside(never, a) || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return false
	}
	if inside(o.Private, a) {
		return true
	}
	return !a.IsPrivate() && !inside(internal, a)
}

func (o *Outbound) allowed(host, port string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, rule := range o.Allow {
		name, only, hasPort := strings.Cut(strings.ToLower(rule), ":")
		if hasPort && only != port || !hasPort && port != "80" && port != "443" {
			continue
		}
		if suffix, wild := strings.CutPrefix(name, "*"); name == host || wild && strings.HasPrefix(suffix, ".") && strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

var errRefused = errors.New("this address is not on the allow list")

// dial resolves the name itself and connects to the address that it checked.
func (o *Outbound) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !o.allowed(host, port) { // the name is checked before any DNS question leaves
		return nil, errRefused
	}
	lookup := o.lookup
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s", host)
	}
	err = errRefused
	for _, a := range addrs {
		if !o.reachable(a) || (port == OutboundPort || port == ModelPort) && own(a) {
			continue
		}
		var c net.Conn
		if c, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// own reports whether a is an address of this container. Its ports are not a way around anything.
func own(a netip.Addr) bool {
	list, err := net.InterfaceAddrs()
	return err != nil || slices.ContainsFunc(list, func(n net.Addr) bool {
		p, err := netip.ParsePrefix(n.String())
		return err != nil || p.Addr().Unmap() == a.Unmap()
	})
}

func (o *Outbound) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		o.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "this is a proxy", http.StatusBadRequest)
		return
	}
	// One request per connection upstream: the host is checked for each of them.
	t := &http.Transport{DialContext: o.dial, DisableKeepAlives: true, DisableCompression: true, ResponseHeaderTimeout: 5 * time.Minute}
	out := r.Clone(r.Context())
	out.RequestURI, out.Host = "", r.URL.Host // the Host header cannot name another site
	dropHop(out.Header)
	resp, err := t.RoundTrip(out)
	if err != nil {
		refuse(w, err)
		return
	}
	defer resp.Body.Close()
	dropHop(resp.Header)
	for k, v := range resp.Header { // a redirect goes back to the worker, which has to ask again
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

var tunnelRest = 2 * time.Minute

func (o *Outbound) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := o.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		refuse(w, err)
		return
	}
	defer up.Close()
	down, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n")
	done := make(chan struct{}, 2)
	pipe := func(dst net.Conn, src io.Reader) {
		io.Copy(dst, src)
		if c, ok := dst.(*net.TCPConn); ok {
			c.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(up, buf)
	go pipe(down, up)
	<-done
	late := time.Now().Add(tunnelRest) // the other side may still have something to say, but not forever
	up.SetDeadline(late)
	down.SetDeadline(late)
	<-done
}

func refuse(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	if errors.Is(err, errRefused) {
		code = http.StatusForbidden
	}
	http.Error(w, "proofmill: "+err.Error(), code)
}

func dropHop(h http.Header) {
	for _, name := range strings.Split(strings.Join(h.Values("Connection"), ","), ",") {
		h.Del(strings.TrimSpace(name))
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(name)
	}
}
