package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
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
