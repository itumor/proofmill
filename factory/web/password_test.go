package web

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/itumor/proofmill/e2e/govern/op"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
)

const (
	fakePassword = "correct-horse-" + "battery"
	fakeVariable = "PROOFMILL_TEST_PANEL"
)

// realCost is what the panel uses. A test that guesses hundreds of times takes the smallest one.
var realCost int

func init() { realCost, hashCost = hashCost, bcrypt.MinCost }

// heard runs do and returns what it wrote to standard error.
func heard(t *testing.T, do func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "said"))
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = was; f.Close() }()
	do()
	b, _ := os.ReadFile(f.Name())
	return string(b)
}

// withPassword starts a panel without a login server. Without a policy file the built-in rules count.
func withPassword(t *testing.T, dir string, login config.Login, rules string) *panel {
	t.Helper()
	p := &panel{t: t, dir: dir, started: make(chan string, 9)}
	gates := map[string]any{"on": true}
	if rules != "" {
		os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte(rules), 0o600)
		gates["policy"] = "policy.yaml"
	}
	c := &config.Config{Dir: dir, Panel: config.Panel{Login: login}, Features: map[string]config.Feature{
		"gates": {On: true, Settings: gates}, "audit": {On: true}, "sandbox": {On: true}}}
	p.Server = httptest.NewUnstartedServer(nil)
	t.Cleanup(p.Close)
	var err error
	if p.s, err = newServer(t.Context(), command.Env{Config: c, Data: dir}, "http://"+p.Listener.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	p.s.start = func(_ context.Context, actor, role string) error { p.started <- actor + " " + role; return nil }
	p.Config.Handler = p.s.handler()
	return p
}

func fromSettings(t *testing.T) config.Login {
	t.Setenv(fakeVariable, fakePassword)
	return config.Login{Password: "env:" + fakeVariable}
}

func browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func typing(user, password string) url.Values {
	return url.Values{"user": {user}, "password": {password}}
}

func (p *panel) logged() string {
	b, err := os.ReadFile(audit.File(p.dir))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(b)
}

func TestPasswordLogin(t *testing.T) {
	p := withPassword(t, t.TempDir(), fromSettings(t), "")
	p.Start()
	c := browser()
	code, page := p.get(c, "/cost?from=mail&x=1")
	if code != 200 || !strings.Contains(page, `name="return" value="/cost?from=mail&amp;x=1"`) {
		t.Fatal("no login page that remembers where to go:", code, page)
	}
	for _, want := range []string{`autocomplete="username"`, `autocomplete="current-password"`, `type="password"`, `<label for="user">`, `<label for="password">`, `name="viewport"`, `lang="en"`} {
		if !strings.Contains(page, want) {
			t.Error("the login page lacks", want)
		}
	}
	if strings.Contains(page, "<script") {
		t.Error("the login page needs a script")
	}

	_, wrongName := p.post(c, "/login", typing("root", fakePassword))
	code, wrongPassword := p.post(c, "/login", typing("admin", "not-the-password"))
	if code != 401 || wrongName != wrongPassword || !strings.Contains(wrongName, "The user name or the password is wrong.") {
		t.Error("the answers tell a wrong name from a wrong password:", code, wrongName, wrongPassword)
	}
	if code, _ := p.post(c, "/start", nil); code != 401 {
		t.Error("a change without a login:", code)
	}

	form := typing(" admin ", fakePassword)
	form.Set("return", "/cost?from=mail&x=1")
	stay := &http.Client{Jar: c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("POST", p.URL+"/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", p.URL)
	resp, err := stay.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/cost?from=mail&x=1" {
		t.Error("the login ends on", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, k := range resp.Cookies() {
		if !k.HttpOnly || k.SameSite != http.SameSiteLaxMode {
			t.Error("a weak cookie:", k.Name)
		}
	}
	if code, page := p.get(c, "/cost"); code != 200 || !strings.Contains(page, "admin, admin") {
		t.Error("not logged in:", code, page)
	}
	if code, _ := p.post(c, "/start", nil); code != 200 || <-p.started != "admin admin" {
		t.Error("the admin cannot start a run:", code)
	}
	if !strings.Contains(p.logged(), `"actor":"admin","action":"login"`) {
		t.Error("the log lacks the login:", p.logged())
	}

	p.post(c, "/logout", nil)
	if _, page := p.get(c, "/cost"); !strings.Contains(page, `action="/login"`) {
		t.Error("still logged in after the logout")
	}
}

// Each of these is the only thing that a page, the log or a message could give away.
func TestPasswordStaysSecret(t *testing.T) {
	dir := t.TempDir()
	var p *panel
	said := heard(t, func() { p = withPassword(t, dir, config.Login{}, "") })
	made := regexp.MustCompile(`the password ([A-Z2-7]{26})\n`).FindStringSubmatch(said)
	if made == nil {
		t.Fatal("the first start prints no password:", said)
	}
	p.Start()
	k, _ := readKept(dir)
	info, err := os.Stat(keptFile(dir))
	if err != nil || info.Mode().Perm() != 0o600 || !strings.HasPrefix(k.Hash, "$2") || realCost < 12 {
		t.Fatal(err, info, k.Hash, realCost)
	}
	c := browser()
	again := heard(t, func() { withPassword(t, dir, config.Login{}, "") })
	said = heard(t, func() {
		p.post(c, "/login", typing("admin", "typed-secret-<b>"))
		if code, page := p.post(c, "/login", typing("admin", made[1])); code != 200 || !strings.Contains(page, "admin, admin") {
			t.Fatal("the printed password does not work:", code, page)
		}
	})
	p.s.tell(true)
	all := map[string]string{"second start": again, "messages": said, "log": p.logged()}
	if again != "" {
		t.Error("the second start says something:", again)
	}
	for _, path := range []string{"/", "/setup", "/log", "/cost", "/approvals", "/autonomy"} {
		_, all[path] = p.get(c, path)
	}
	b, _ := os.ReadFile(keptFile(dir))
	if strings.Contains(string(b), made[1]) {
		t.Error("the data folder holds the password")
	}
	note, wrong := LoginNote(p.s.config(), dir, false)
	all["doctor"] = note + wrong
	for where, text := range all {
		for _, secret := range []string{made[1], k.Hash, k.Key, "typed-secret"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s gives away %.6s: %s", where, secret, text)
			}
		}
	}
}

// cookies returns what a thief would take.
func (p *panel) cookies(c *http.Client) []*http.Cookie {
	home, _ := url.Parse(p.URL)
	return c.Jar.Cookies(home)
}

func (p *panel) thief(stolen []*http.Cookie) *http.Client {
	home, _ := url.Parse(p.URL)
	c := browser()
	c.Jar.SetCookies(home, stolen)
	return c
}

// send runs the command panel password with text on its standard input.
func send(t *testing.T, e command.Env, text string, args ...string) error {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "in")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	io.WriteString(in, text)
	in.Seek(0, 0)
	return setPassword(t.Context(), e, args, in)
}

func TestNewPasswordEndsLogins(t *testing.T) {
	dir := t.TempDir()
	var p *panel
	heard(t, func() { p = withPassword(t, dir, config.Login{}, "") })
	p.Start()
	e := command.Env{Config: p.s.config(), Data: dir, Actor: "local:me"}
	for text, want := range map[string]string{"short\n": "at least 12", "": "no password to read", strings.Repeat("x", 1001): "up to 1000", "arrow-key-\x1b[A-here": "no page can send"} {
		if err := send(t, e, text); err == nil || !strings.Contains(err.Error(), want) || text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("%.20q: %v", text, err)
		}
	}
	if err := send(t, e, "", fakePassword); err == nil || strings.Contains(err.Error(), fakePassword) {
		t.Error("a password as an argument:", err)
	}
	if err := send(t, e, fakePassword+"\n"); err != nil {
		t.Fatal(err)
	}
	c := browser()
	if code, _ := p.post(c, "/login", typing("admin", fakePassword)); code != 200 {
		t.Fatal("the new password does not work at once:", code)
	}
	stolen := p.cookies(c)
	if _, page := p.get(p.thief(stolen), "/cost"); !strings.Contains(page, "admin, admin") {
		t.Fatal("control: a stolen cookie works until the password changes")
	}
	if err := send(t, e, "another-long-password"); err != nil { // no line break at the end
		t.Fatal(err)
	}
	if _, page := p.get(p.thief(stolen), "/cost"); !strings.Contains(page, `action="/login"`) {
		t.Error("a stolen cookie outlives the password")
	}
	if code, _ := p.post(p.thief(stolen), "/start", nil); code != 401 {
		t.Error("a stolen cookie starts a run:", code)
	}
	r := httptest.NewRequest("POST", "/login", nil)
	for _, k := range stolen {
		r.AddCookie(k)
	}
	if a, _ := p.s.admin(); p.s.known(r, a) != "" {
		t.Error("the cookie of the browser outlives the password")
	}
	if log := p.logged(); strings.Count(log, `"login.password"`) != 2 || strings.Contains(log, "another-long") {
		t.Error("the log:", log)
	}
	e.Config = &config.Config{Panel: config.Panel{Login: config.Login{Password: "env:X"}}}
	if err := send(t, e, fakePassword); err == nil || !strings.Contains(err.Error(), "change it there") {
		t.Error("the command changes a password that the settings name:", err)
	}
}

// try sends one login without a network, so that a test can move the clock.
func (p *panel) try(from, password string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", p.s.public.String()+"/login", strings.NewReader(typing("admin", password).Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", p.s.public.String())
	r.RemoteAddr = from
	for _, k := range cookies {
		r.AddCookie(k)
	}
	w := httptest.NewRecorder()
	p.s.handler().ServeHTTP(w, r)
	return w
}

func TestSettingsChangeEndsLogins(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	os.WriteFile(file, []byte(fakePassword+"\n"), 0o600)
	synctest.Test(t, func(t *testing.T) {
		p := withPassword(t, t.TempDir(), config.Login{Password: "file:" + file}, "")
		open := func(cookies []*http.Cookie) int {
			r := httptest.NewRequest("GET", p.s.public.String()+"/cost", nil)
			for _, k := range cookies {
				r.AddCookie(k)
			}
			w := httptest.NewRecorder()
			p.s.handler().ServeHTTP(w, r)
			return w.Code
		}
		mine := p.try("192.0.2.1:1", fakePassword).Result().Cookies()
		if code := open(mine); code != 200 {
			t.Fatal("control:", code)
		}
		os.WriteFile(file, []byte("another-long-password"), 0o600)
		time.Sleep(time.Minute)
		if code := open(mine); code != 303 {
			t.Error("the session outlives the password:", code)
		}
		mine = p.try("192.0.2.1:1", "another-long-password").Result().Cookies()
		if code := open(mine); code != 200 {
			t.Error("the new password does not work:", code)
		}
		c := *p.s.config()
		c.Panel.Login.User = "boss"
		p.s.mu.Lock()
		p.s.env.Config = &c
		p.s.mu.Unlock()
		if code := open(mine); code != 303 {
			t.Error("the session outlives the user name:", code)
		}
		// A password that cannot be read lets nobody in, and never falls back to another one.
		os.WriteFile(file, []byte("short"), 0o600)
		time.Sleep(time.Minute)
		if w := p.try("192.0.2.1:1", "short"); w.Code != 500 || strings.Contains(w.Body.String(), "short") {
			t.Error("a short password counts:", w.Code, w.Body)
		}
	})
}

func TestGuessing(t *testing.T) {
	login := fromSettings(t)
	synctest.Test(t, func(t *testing.T) {
		p := withPassword(t, t.TempDir(), login, "")
		mine := p.try("192.0.2.1:1", fakePassword).Result().Cookies()
		const proxy = "192.0.2.1:9"
		hashes := 0
		for range 50 {
			switch w := p.try(proxy, "a-wrong-password"); w.Code {
			case 401:
				hashes++
			case 429:
				if w.Header().Get("Retry-After") == "" {
					t.Error("no hint when to come back")
				}
			default:
				t.Fatal(w.Code)
			}
		}
		if hashes != 5 {
			t.Error("tries of one address:", hashes)
		}
		if w := p.try(proxy, fakePassword); w.Code != 429 {
			t.Error("a guess that is right gets through a bucket that is empty:", w.Code)
		}
		// Behind the same proxy, the browser of the admin has tries of its own. A forged cookie has none.
		if w := p.try(proxy, fakePassword, mine...); w.Code != 303 {
			t.Error("the attacker locks the admin out:", w.Code)
		}
		if w := p.try(proxy, fakePassword, &http.Cookie{Name: p.s.cookie("browser", "", 0).Name, Value: "me." + strings.Repeat("0", 64)}); w.Code != 429 {
			t.Error("a forged cookie has tries:", w.Code)
		}
		if w := p.try("198.51.100.7:1", fakePassword); w.Code != 303 {
			t.Error("another address has to wait too:", w.Code)
		}
		for range 20 { // a stolen browser cookie gives ten tries, not more
			if w := p.try(proxy, "a-wrong-password", mine...); w.Code == 429 {
				hashes = -1
				break
			}
		}
		if hashes != -1 {
			t.Error("a browser that logged in before may guess for ever")
		}
		time.Sleep(time.Minute)
		if w := p.try(proxy, fakePassword); w.Code != 303 {
			t.Error("locked out for good:", w.Code)
		}

		// A try that comes back to a full bucket makes it no bigger.
		p.s.door.give("panel")
		if left := p.s.door.left["panel"].left; left > 20 {
			t.Error("tries of the whole panel:", left)
		}

		// Somebody with many addresses meets the bucket of the whole panel, and fills no memory.
		time.Sleep(time.Hour)
		hashes = 0
		for i := range 2000 {
			if w := p.try(fmt.Sprintf("[2001:db8:%x::1]:1", i), "a-wrong-password"); w.Code == 401 {
				hashes++
			}
		}
		if hashes != 20 || len(p.s.door.left) > 50 {
			t.Errorf("%d tries, %d addresses in memory", hashes, len(p.s.door.left))
		}
		if a, b := address(&http.Request{RemoteAddr: "[2001:db8:1:2:3::4]:1"}), address(&http.Request{RemoteAddr: "[2001:db8:1:2:ffff::5]:2"}); a != b {
			t.Error("one house has two addresses:", a, b)
		}
		time.Sleep(time.Hour)
	})
}

func TestRefusedLoginsInTheLog(t *testing.T) {
	login := fromSettings(t)
	synctest.Test(t, func(t *testing.T) {
		p := withPassword(t, t.TempDir(), login, "")
		tries := func() (n []int) {
			recs, _ := p.s.log.Records()
			for _, r := range recs {
				var d struct{ Tries int }
				if r.Action == "login.refused" {
					json.Unmarshal(r.Detail, &d)
					n = append(n, d.Tries)
				}
			}
			return n
		}
		for range 9 {
			p.try("192.0.2.1:1", "typed-secret-text")
		}
		if n := tries(); len(n) != 0 {
			t.Error("a record before the series is over:", n)
		}
		time.Sleep(2 * time.Minute)
		if n := tries(); fmt.Sprint(n) != "[9]" {
			t.Error("one series:", n)
		}
		for range 60 * 6 { // an attack of an hour
			p.try("192.0.2.1:1", "typed-secret-text")
			time.Sleep(10 * time.Second)
		}
		time.Sleep(20 * time.Minute)
		n, sum := tries(), 0
		for _, x := range n {
			sum += x
		}
		if len(n) < 6 || len(n) > 8 || sum != 9+360 {
			t.Error("an hour of tries:", n)
		}
		if strings.Contains(p.logged(), "typed-secret") {
			t.Error("the log holds what somebody typed")
		}
	})
}

func TestPasswordForms(t *testing.T) {
	p := withPassword(t, t.TempDir(), fromSettings(t), "")
	p.Start()
	for name, c := range map[string]struct {
		header []string
		want   int
	}{
		"another site":       {[]string{"Origin", "https://evil.example.com"}, 403},
		"another fetch site": {[]string{"Sec-Fetch-Site", "cross-site"}, 403},
		"no origin":          {[]string{"X", "y"}, 403},
		"foreign name":       {[]string{"Host", "evil.example.com", "Origin", "http://evil.example.com"}, 421},
		"own page (control)": {nil, 200},
	} {
		b := browser()
		if code, _ := p.post(b, "/login", typing("admin", fakePassword), c.header...); code != c.want || (len(p.cookies(b)) > 0) != (c.want == 200) {
			t.Errorf("%s: %d, %d cookies", name, code, len(p.cookies(b)))
		}
	}
	if code, page := p.get(browser(), "/login?user=admin&password="+fakePassword); code != 200 || !strings.Contains(page, `action="/login"`) || strings.Contains(page, fakePassword) {
		t.Error("an address logs in:", code)
	}

	for back, want := range map[string]string{"//evil.example.com": "/", `/\evil.example.com`: "/", "https://evil.example.com": "/", `/cost?"><script>alert(1)</script>`: `/cost?&#34;&gt;&lt;script&gt;`} {
		form := typing(`"><img src=x onerror=alert(1)>typed-name`, "typed-secret-text")
		form.Set("return", back)
		p.s.door.left = map[string]bucket{}
		code, page := p.post(browser(), "/login", form)
		if code != 401 || strings.Contains(page, "<img") || strings.Contains(page, "<script") || strings.Contains(page, "typed-") || !strings.Contains(page, `name="return" value="`+want) {
			t.Errorf("%s: %d %s", back, code, page)
		}
	}
	p.s.tell(true)
	if log := p.logged(); strings.Contains(log, "typed-") || !strings.Contains(log, "login.refused") {
		t.Error("the log:", log)
	}
	if code, page := p.post(browser(), "/login", typing("admin", strings.Repeat("x", 1<<20))); code != 401 && code != 429 {
		t.Error("a megabyte:", code, page)
	}
}

// bcrypt alone would read 72 bytes and take every password that starts with them.
func TestLongPassword(t *testing.T) {
	long := strings.Repeat("ä", 200)
	t.Setenv(fakeVariable, long+"1")
	p := withPassword(t, t.TempDir(), config.Login{User: "boss", Password: "env:" + fakeVariable}, "")
	p.Start()
	if code, _ := p.post(browser(), "/login", typing("boss", long+"2")); code != 401 {
		t.Error("the end of a long password does not count:", code)
	}
	if code, _ := p.post(browser(), "/login", typing("boss", long+"1")); code != 200 {
		t.Error("control:", code)
	}
}

func TestManyTriesAtOnce(t *testing.T) {
	p := withPassword(t, t.TempDir(), fromSettings(t), "")
	p.Start()
	var all sync.WaitGroup
	codes := make(chan int, 100)
	for range 100 {
		all.Go(func() {
			resp, err := http.DefaultClient.Do(func() *http.Request {
				r, _ := http.NewRequest("POST", p.URL+"/login", strings.NewReader(typing("admin", "a-wrong-password").Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", p.URL)
				return r
			}())
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		})
	}
	all.Wait()
	close(codes)
	n := map[int]int{}
	for code := range codes {
		n[code]++
	}
	// A slow machine may fill a bucket a little while the first tries are at work.
	if n[401] < 5 || n[401] > 8 || n[401]+n[429] != 100 {
		t.Error(n)
	}
}

// The policy file has the last word, on the login and on the rights.
func TestPolicyOverPassword(t *testing.T) {
	provider := op.New()
	t.Cleanup(provider.Close)
	const rules = "people:\n  - { id: paul@example.com, role: approver }\n  - { id: admin, role: viewer, also: [admin-tracker] }\n"
	p := withPassword(t, t.TempDir(), fromSettings(t), "version: 1\n"+rules)
	p.Start()
	c := browser()
	if code, _ := p.post(c, "/login", typing("admin", fakePassword)); code != 200 {
		t.Fatal(code)
	}
	for requester, want := range map[string]int{"admin-tracker": 403, "somebody": 403, "paul@example.com": 200} {
		w := p.want(requester, "x")
		if code, text := p.post(c, "/approvals", url.Values{"hash": {w.Hash()}, "answer": {"approve"}}); code != want {
			t.Errorf("approve for %s: %d %s", requester, code, text)
		}
	}
	server := "version: 2\nlogin: { issuer: '" + provider.URL + "', client_id: " + op.Client + " }\n"
	os.WriteFile(filepath.Join(p.dir, "policy.yaml"), []byte(server+rules), 0o600)
	if code, _ := p.post(c, "/start", nil); code != 401 {
		t.Error("the session outlives the change to a login server:", code)
	}
	if code, page := p.post(browser(), "/login", typing("admin", fakePassword)); code != 404 {
		t.Error("the password still counts:", code, page)
	}
	if code, page := p.get(c, "/login"); code != 503 || strings.Contains(page, "<form") {
		t.Error("the login page:", code, page)
	}
	if code, _ := p.get(c, "/callback?code=x&state=y"); code != 404 {
		t.Error("the callback without a provider:", code)
	}
	os.WriteFile(filepath.Join(p.dir, "policy.yaml"), []byte("version: 3\n"+rules), 0o600)
	if code, _ := p.post(c, "/start", nil); code != 401 {
		t.Error("an ended session works again without the login server:", code)
	}
	if code, _ := p.post(c, "/login", typing("admin", fakePassword)); code != 200 {
		t.Error("the password does not count again:", code)
	}
}

func TestLoginNote(t *testing.T) {
	dir := t.TempDir()
	set := func(login config.Login) *config.Config {
		return &config.Config{Dir: dir, Panel: config.Panel{Login: login}}
	}
	t.Setenv(fakeVariable, "short")
	for name, c := range map[string]struct {
		login       config.Login
		offline     bool
		note, wrong string
	}{
		"nothing yet":  {config.Login{}, false, "user name admin and a password. There is none yet", ""},
		"not set":      {config.Login{User: "boss", Password: "env:PROOFMILL_NOT_SET"}, false, "user name boss", "PROOFMILL_NOT_SET is empty or not set"},
		"offline":      {config.Login{Password: "env:PROOFMILL_NOT_SET"}, true, "panel.login.password names it", ""},
		"short secret": {config.Login{Password: "env:" + fakeVariable}, false, "names it", "at least 12 characters"},
	} {
		note, wrong := LoginNote(set(c.login), dir, c.offline)
		if !strings.Contains(note, c.note) || cmp.Or(c.wrong, "none") != "none" && !strings.Contains(wrong, c.wrong) || c.wrong == "" && wrong != "" || strings.Contains(wrong, "short") {
			t.Errorf("%s: %s / %s", name, note, wrong)
		}
	}
	if _, err := os.Stat(keptFile(dir)); err == nil {
		t.Error("doctor made a password")
	}
}

// Every page and form that this program has or gets later needs a login, besides the few that make one.
func TestEveryPageNeedsTheLogin(t *testing.T) {
	p := withPassword(t, t.TempDir(), fromSettings(t), "")
	p.Start()
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	stranger := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`mux\.HandleFunc\("(GET|POST) (/[^"]*)"`).FindAllStringSubmatch(string(source), -1) {
		seen[m[1]+m[2]] = true
		switch path := strings.TrimSuffix(m[2], "{$}"); {
		case slices.Contains([]string{"/login", "/callback", "/enter", "/logout"}, path):
		case m[1] == "GET":
			resp, err := stranger.Get(p.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 303 || resp.Header.Get("Location") != "/login" {
				t.Error("GET", path, "without a login:", resp.StatusCode)
			}
		default:
			if code, _ := p.post(stranger, path, nil); code != 401 {
				t.Error("POST", path, "without a login:", code)
			}
		}
	}
	for _, one := range []string{"GET/setup/automation", "POST/setup/automation", "POST/start", "POST/stop", "GET/{$}"} {
		if !seen[one] {
			t.Error("this test does not find", one)
		}
	}
	if control.Stopped(p.dir) != nil || len(p.started) != 0 {
		t.Error("a stranger stopped or started the factory")
	}
}

// Auto mode asks a login with a password for the same as any other admin.
func TestPasswordAndAutoMode(t *testing.T) {
	login := fromSettings(t)
	automated(t) // what this version can do
	dir := t.TempDir()
	file := filepath.Join(dir, "factory.yaml")
	write := func(more string) *config.Config {
		if err := os.WriteFile(file, []byte(settings+"panel: { login: { password: '"+login.Password+"' } }\n"+more), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	p := withPassword(t, dir, login, "version: 1\n")
	p.s.env.File, p.s.env.Config = file, write("allow_auto_mode: false\n")
	p.s.env.Load = func() (*config.Config, error) { return config.Load(file, config.ChangesFile(dir)) }
	p.Start()
	c := browser()
	if code, _ := p.post(c, "/login", typing("admin", fakePassword)); code != 200 {
		t.Fatal(code)
	}
	if code, _ := p.get(c, at); code != 200 {
		t.Error("the page:", code)
	}
	if code, page := p.post(c, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 422 || p.route().AutoMode {
		t.Error("the password goes over allow_auto_mode:", code, page)
	}
	write("")
	p.get(c, at) // reads the file again
	if code, _ := p.post(c, at, p.flip("save", "auto_mode", "on")); code != 422 || p.route().AutoMode {
		t.Error("without the tick:", code)
	}
	if code, _ := p.post(c, at, p.flip("save", "auto_mode", "on", "sure", "on")); code != 200 || !p.route().AutoMode {
		t.Error("with the tick:", code)
	}
	if code, _ := p.post(c, "/stop", nil); code != 200 || control.Stopped(dir) == nil {
		t.Error("stop:", code)
	}

	// A new password ends the rights with the session.
	stolen := p.cookies(c)
	t.Setenv(fakeVariable, "another-long-password")
	p.s.door.looked = time.Time{}
	for path, form := range map[string]url.Values{at: p.flip("save"), "/start": nil, "/stop": nil} {
		if code, _ := p.post(p.thief(stolen), path, form); code != 401 {
			t.Error(path, "with the old password:", code)
		}
	}
	if control.Stopped(dir) == nil || !p.route().AutoMode || len(p.started) != 0 {
		t.Error("the old session changed something")
	}
	if log := p.logged(); strings.Count(log, `"config.changed"`) != 1 || strings.Contains(log, fakePassword) {
		t.Error("the log:", log)
	}
}
