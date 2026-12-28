package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/waittest"
)

func TestReachable(t *testing.T) {
	o := &Outbound{Private: prefixes("10.1.0.0/16", "169.254.0.0/16")}
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "10.1.2.3": true,
		"10.2.0.1": false, "127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false, "192.168.1.1": false, "172.17.0.1": false,
		"169.254.169.254": false, "::ffff:169.254.169.254": false, "::ffff:127.0.0.1": false, "fd00:ec2::254": false, "fe80::1": false,
		"fe80::1%eth0": false, "fc00::1": false, "100.100.100.200": false, "100.64.0.1": false, "168.63.129.16": false,
		"64:ff9b::a9fe:a9fe": false, "2002:a9fe:a9fe::1": false, "::169.254.169.254": false, "224.0.0.1": false, "255.255.255.255": false,
	} {
		if got := o.reachable(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

// No setting opens these, whatever range a person writes.
func TestNeverReachable(t *testing.T) {
	o := &Outbound{Private: prefixes("0.0.0.0/0", "::/0")}
	for _, addr := range []string{"169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:42::42", "fec0::1", "fe80::1", "::1", "127.0.0.1",
		"100.100.100.200", "168.63.129.16", "64:ff9b::a9fe:a9fe", "64:ff9b:1::a9fe:a9fe", "2002:a9fe:a9fe::1", "::a9fe:a9fe", "::ffff:0:a9fe:a9fe", "::ffff:169.254.169.254"} {
		if o.reachable(netip.MustParseAddr(addr)) {
			t.Error(addr)
		}
	}
	if !o.reachable(netip.MustParseAddr("fd12:3456::1")) || !o.reachable(netip.MustParseAddr("10.0.0.1")) {
		t.Error("control: the setting opens nothing")
	}
}

func TestAllowed(t *testing.T) {
	o := &Outbound{Allow: []string{"registry.npmjs.org", "*.Example.com", "git.local:3000"}}
	for addr, want := range map[string]bool{
		"registry.npmjs.org:443": true, "REGISTRY.npmjs.org.:443": true, "a.b.example.com:80": true, "git.local:3000": true,
		"registry.npmjs.org:22": false, "example.com:443": false, "evilexample.com:443": false, "registry.npmjs.org.evil.net:443": false,
		"git.local:443": false, "169.254.169.254:80": false, ".example.com:443": false, "": false,
	} {
		host, port, _ := net.SplitHostPort(addr)
		if got := o.allowed(host, port); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

// through starts the proxy and returns a client that uses it. Every name resolves to addr.
func through(t *testing.T, o *Outbound, addr string) (*http.Client, *int) {
	t.Helper()
	asked := new(int)
	o.lookup = func(context.Context, string) ([]netip.Addr, error) {
		*asked++
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	p := httptest.NewServer(o)
	t.Cleanup(p.Close)
	u, _ := url.Parse(p.URL)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}, asked
}

func TestForward(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/away" {
			http.Redirect(w, r, "http://other.test/", http.StatusFound)
			return
		}
		io.WriteString(w, "hello "+r.Host+r.Header.Get("Proxy-Authorization"))
	}))
	defer site.Close()
	_, port, _ := net.SplitHostPort(site.Listener.Addr().String())
	allow := []string{"good.test:" + port}

	// Loopback is never reachable, also for an allowed name and with the range opened.
	c, _ := through(t, &Outbound{Allow: allow, Private: prefixes("127.0.0.0/8")}, "127.0.0.1")
	if r, err := c.Get("http://good.test:" + port); err != nil || r.StatusCode != 403 {
		t.Fatal("a name that points to loopback was reached:", err, r)
	}

	// A private address of this machine stands in for an allowed site.
	ip := ownAddress(t)
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skip("cannot listen on", ip)
	}
	go http.Serve(l, site.Config.Handler)
	defer l.Close()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	allow = []string{"good.test:" + port}
	own := []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr(ip), 32)}

	c, _ = through(t, &Outbound{Allow: allow, Private: own}, ip)
	r, err := c.Get("http://good.test:" + port)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r.Body); string(b) != "hello good.test:"+port {
		t.Errorf("%d %q", r.StatusCode, b)
	}
	req, _ := http.NewRequest("GET", "http://good.test:"+port, nil)
	req.Host = "other.test"
	if r, err := c.Do(req); err != nil {
		t.Error(err)
	} else if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), "other.test") {
		t.Errorf("the site saw another host: %s", b)
	}
	if r, err := c.Get("http://good.test:" + port + "/away"); err != nil || r.StatusCode != 403 {
		t.Error("the redirect was followed:", err, r)
	}
	c, asked := through(t, &Outbound{Allow: allow, Private: own}, ip)
	if r, err := c.Get("http://secret-in-a-name.other.test:" + port); err != nil || r.StatusCode != 403 || *asked != 0 {
		t.Error("an unknown name was resolved or reached:", err, *asked)
	}
	if _, err := c.Get("https://other.test:" + port); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Error("CONNECT to an unknown host:", err)
	}
	// Without the range, the same address stays closed.
	c, _ = through(t, &Outbound{Allow: allow}, ip)
	if r, err := c.Get("http://good.test:" + port); err != nil || r.StatusCode != 403 {
		t.Error("a private address was reached without a setting:", err, r)
	}
}

// The name is asked once, and the connection goes to the address that was checked.
func TestDialUsesTheCheckedAddress(t *testing.T) {
	ip := ownAddress(t)
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skip("cannot listen on", ip)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	// "localhost" resolves to loopback everywhere, so a second lookup would end there and fail.
	o := &Outbound{Allow: []string{"localhost:" + port, "localhost:" + ModelPort}, Private: []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr(ip), 32)},
		lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(ip)}, nil }}
	c, err := o.dial(t.Context(), "tcp", "localhost:"+port)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := o.dial(t.Context(), "tcp", "localhost:"+ModelPort); !errors.Is(err, errRefused) {
		t.Error("the proxy opens its own port:", err)
	}
}

func TestTunnelEndsWithoutTheSite(t *testing.T) {
	defer func(d time.Duration) { tunnelRest = d }(tunnelRest)
	tunnelRest = 50 * time.Millisecond
	ip := ownAddress(t)
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skip("cannot listen on", ip)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	o := &Outbound{Allow: []string{"x.test:" + port}, Private: []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr(ip), 32)},
		lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(ip)}, nil }}
	ended := make(chan struct{})
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { o.ServeHTTP(w, r); close(ended) }))
	defer p.Close()
	worker, err := net.Dial("tcp", p.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(worker, "CONNECT x.test:%s HTTP/1.1\r\nHost: x\r\n\r\n", port)
	site, err := l.Accept() // it never closes
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	worker.Close()
	select {
	case <-ended:
	case <-time.After(waittest.HangGuard):
		t.Error("the tunnel stays open")
	}
}

func TestGuard(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	open := l.Addr().(*net.TCPAddr)
	t.Setenv("KUBERNETES_SERVICE_HOST", "127.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", strconv.Itoa(open.Port))
	if guard(t.Context(), []string{"500ms"}) == nil {
		t.Error("an address that answers passes")
	}
	ended, stop := context.WithCancel(t.Context())
	stop()
	if guard(ended, []string{"500ms"}) == nil {
		t.Error("a test that did not run passes")
	}
	l.Close()
	if err := guard(t.Context(), []string{"5s"}); err != nil {
		t.Error("control: a closed address:", err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if guard(t.Context(), []string{"500ms"}) == nil {
		t.Error("no address passes")
	}
}

func ownAddress(t *testing.T) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			return n.IP.String()
		}
	}
	t.Skip("no private address on this machine")
	return ""
}
