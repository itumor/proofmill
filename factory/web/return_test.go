package web

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoginReturns(t *testing.T) {
	p := newPanel(t)
	p.op.As("vera@example.com", nil, nil)
	home, _ := url.Parse(p.URL)
	browser := func() (follow, noFollow *http.Client) {
		jar, _ := cookiejar.New(nil)
		return &http.Client{Jar: jar}, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	// open returns the address on which the browser ends, or to which it is sent.
	open := func(c *http.Client, address string, header ...string) string {
		t.Helper()
		req, err := http.NewRequest("GET", address, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if to := resp.Header.Get("Location"); to != "" {
			return to
		}
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", address, resp.StatusCode)
		}
		return strings.TrimPrefix(resp.Request.URL.String(), p.URL)
	}
	set := func(c *http.Client, l login) {
		c.Jar.SetCookies(home, []*http.Cookie{p.s.cookie("login", p.s.seal(l), time.Minute)})
	}
	pending := func(c *http.Client) login {
		t.Helper()
		for _, k := range c.Jar.Cookies(home) {
			if k.Name == p.s.cookie("login", "", 0).Name {
				if l, ok := p.s.unseal(k.Value); ok {
					return l
				}
			}
		}
		t.Fatal("no login cookie")
		return login{}
	}
	soon := time.Now().Add(time.Minute).Unix()

	// What a person opens.
	long := "/log?action=" + strings.Repeat("&", 1000)
	for page, want := range map[string]string{
		"/":                          "/",
		"/approvals":                 "/approvals",
		"/log?action=usage":          "/log?action=usage",
		"/log?action=usage&job=T%2F": "/log?action=usage&job=T%2F",
		"/login":                     "/",
		long:                         "/",
	} {
		c, _ := browser()
		if got := open(c, p.URL+page); got != want {
			t.Errorf("%.40s ends on %.40s, want %s", page, got, want)
		}
	}

	// The address never carries the page.
	_, c := browser()
	if got := open(c, p.URL+"/approvals"); got != "/login" {
		t.Error("sent to", got)
	}
	if got := open(c, p.URL+"/login"); strings.Contains(got, "approvals") {
		t.Error("the page is in the address:", got)
	}

	// What a cookie may hold. Both the start of the login and its end look at it.
	for page, want := range map[string]string{
		"/approvals":                     "/approvals", // control
		"//evil.example.com":             "/",
		"https://evil.example.com":       "/",
		"https://evil.example.com/x":     "/",
		`/\evil.example.com`:             "/",
		`\\evil.example.com`:             "/",
		"/\t/evil.example.com":           "/",
		"///evil.example.com":            "/",
		"javascript:alert(1)":            "/",
		"approvals":                      "/",
		"":                               "/",
		"/" + strings.Repeat("a", 1<<12): "/",
	} {
		if got := inside(page); got != want {
			t.Errorf("inside(%.40q) = %.40q", page, got)
		}
		follow, noFollow := browser()
		set(follow, login{Return: page, Expires: soon})
		to := open(noFollow, p.URL+"/login")
		l := pending(follow)
		if l.Return != want {
			t.Errorf("the login remembers %.40q for %.40q", l.Return, page)
		}
		l.Return = page
		set(follow, l)
		back := open(noFollow, to)
		if got := open(noFollow, back); got != want {
			t.Errorf("the callback sends %.40q to %.40q", page, got)
		}
	}

	// The longest page that is remembered still fits in a cookie.
	fits := "/" + strings.Repeat("a", maxReturn-3)
	if inside(fits) != fits || inside(fits+"a") != "/" {
		t.Error("the limit is not maxReturn")
	}
	full := login{State: random(), Nonce: random(), Verifier: random(), Expires: soon, Return: fits}
	if n := len("__Host-login-65535=" + p.s.seal(full)); n > 4096 {
		t.Error("the cookie has", n, "bytes")
	}

	// A cookie without a full login never passes the callback.
	for name, l := range map[string]login{
		"only a page": {Return: "/approvals", Expires: soon},
		"no state":    {Nonce: "n", Verifier: "v", Expires: soon},
		"no nonce":    {State: "s", Verifier: "v", Expires: soon},
		"no verifier": {State: "s", Nonce: "n", Expires: soon},
	} {
		c, _ := browser()
		set(c, l)
		if code, text := p.get(c, "/callback?code=x&state="+l.State); code != http.StatusForbidden || !strings.Contains(text, "not started here") {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}

	// The script of an open page does not touch a login under way; a person who opens a page does.
	for name, c := range map[string]struct {
		header []string
		keeps  bool
	}{
		"script":                     {[]string{"Sec-Fetch-Mode", "cors", "Accept", "*/*"}, true},
		"script, old browser":        {[]string{"Accept", "*/*"}, true},
		"person (control)":           {[]string{"Sec-Fetch-Mode", "navigate", "Accept", "text/html,*/*;q=0.8"}, false},
		"person, old browser (same)": {[]string{"Accept", "text/html,*/*;q=0.8"}, false},
	} {
		_, noFollow := browser()
		open(noFollow, p.URL+"/approvals")
		open(noFollow, p.URL+"/login")
		before := pending(noFollow)
		if got := open(noFollow, p.URL+"/cost", c.header...); got != "/login" {
			t.Errorf("%s: sent to %s", name, got)
		}
		if kept := pending(noFollow) == before; kept != c.keeps {
			t.Errorf("%s: login kept: %v", name, kept)
		}
	}

	// A direct visit to the login forgets the page of an older login that was not finished.
	follow, noFollow := browser()
	open(noFollow, p.URL+"/approvals")
	open(noFollow, p.URL+"/login")
	if got := open(follow, p.URL+"/login"); got != "/" {
		t.Error("a direct visit ends on", got)
	}
}
