package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/control"
)

const checkButton = `action="/setup/check"`

func TestCheckProject(t *testing.T) {
	p, _ := withFile(t)
	var asked []int
	var answer []string
	p.s.doctor = func(_ context.Context, e command.Env, n int) []string {
		if e.Config == nil || e.Data != p.dir {
			t.Error("the check does not know the factory:", e)
		}
		asked = append(asked, n)
		return answer
	}
	form := url.Values{"n": {"0"}}
	for _, who := range []string{"admin@example.com", "otto@example.com"} {
		c, _, _ := p.login(who, nil, nil)
		if _, page := p.get(c, "/setup"); !strings.Contains(page, checkButton) {
			t.Error("no button for", who)
		}
		answer = nil
		if code, page := p.post(c, "/setup/check", form); code != 200 || !strings.Contains(page, "Check of Shop") || !strings.Contains(page, "No problems found.") {
			t.Error("healthy:", who, code, page)
		}
		answer = []string{"Route 1 cannot write to shop/web: 401 <b>."}
		if code, page := p.post(c, "/setup/check", form); code != 200 || !strings.Contains(page, "<li>Route 1 cannot write to shop/web: 401 &lt;b&gt;.</li>") || strings.Contains(page, "No problems found") {
			t.Error("a problem:", who, code, page)
		}
		for _, n := range []string{"", "-1", "1", "x"} {
			if code, _ := p.post(c, "/setup/check", url.Values{"n": {n}}); code != 404 {
				t.Errorf("project %q: %d", n, code)
			}
		}
	}
	if len(asked) != 4 {
		t.Error("asked:", asked)
	}
	for _, who := range []string{"vera@example.com", "paul@example.com"} {
		c, _, _ := p.login(who, nil, nil)
		if _, page := p.get(c, "/setup"); strings.Contains(page, checkButton) {
			t.Error("a button for", who)
		}
		if code, _ := p.post(c, "/setup/check", form); code != 403 {
			t.Error(who, code)
		}
	}
	c, _, _ := p.login("otto@example.com", nil, nil)
	if code, _ := p.post(c, "/setup/check", form, "Origin", "https://evil.example.com"); code != 403 {
		t.Error("from another site:", code)
	}
	if len(asked) != 4 {
		t.Error("a refused check ran:", asked)
	}
}

func TestOneCheckForEachPerson(t *testing.T) {
	p, _ := withFile(t)
	begun, release := make(chan bool), make(chan bool)
	p.s.doctor = func(context.Context, command.Env, int) []string { begun <- true; <-release; return nil }
	otto, _, _ := p.login("otto@example.com", nil, nil)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	form, done := url.Values{"n": {"0"}}, make(chan int, 2)
	check := func(c *http.Client) { code, _ := p.post(c, "/setup/check", form); done <- code }
	go check(otto)
	<-begun
	if code, page := p.post(otto, "/setup/check", form); code != 409 || !strings.Contains(page, "still runs") {
		t.Error("two at once:", code, page)
	}
	go check(admin)
	<-begun // another person does not wait
	release <- true
	release <- true
	if a, b := <-done, <-done; a != 200 || b != 200 {
		t.Error(a, b)
	}
	go check(otto)
	<-begun
	release <- true
	if code := <-done; code != 200 {
		t.Error("the next one:", code)
	}
}

// The page comes within a minute, whatever a server or a program does.
func TestCheckEnds(t *testing.T) {
	p, _ := withFile(t)
	p.s.sessions["x"] = session{id: "local", expires: time.Now().AddDate(100, 0, 0)}
	p.s.local = true
	cookie := p.s.cookie("session", "x", time.Hour)
	ask := func() (int, string, time.Duration) {
		r := httptest.NewRequest("POST", p.URL+"/setup/check", strings.NewReader("n=0"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", p.URL)
		r.AddCookie(cookie)
		w, start := httptest.NewRecorder(), time.Now()
		p.s.handler().ServeHTTP(w, r)
		b, _ := io.ReadAll(w.Body)
		return w.Code, string(b), time.Since(start)
	}
	synctest.Test(t, func(t *testing.T) {
		p.s.life = t.Context()
		p.s.doctor = func(ctx context.Context, _ command.Env, _ int) []string {
			<-ctx.Done()
			return []string{"Route 1 cannot write to shop/web: " + ctx.Err().Error() + "."}
		}
		if code, page, took := ask(); code != 200 || took >= time.Minute || !strings.Contains(page, "shop/web: context deadline exceeded") {
			t.Error("a silent server:", code, took, page)
		}
		release := make(chan bool)
		p.s.doctor = func(context.Context, command.Env, int) []string { <-release; return nil }
		if code, page, took := ask(); code != 200 || took >= time.Minute || !strings.Contains(page, "did not answer within a minute") || strings.Contains(page, "No problems") {
			t.Error("a program that never ends:", code, took, page)
		}
		if code, _, _ := ask(); code != 409 {
			t.Error("checks that never end pile up:", code)
		}
		close(release)
		synctest.Wait()
		if code, page, _ := ask(); code != 200 || !strings.Contains(page, "No problems found") {
			t.Error("control:", code, page)
		}
	})
}

// The check sees a switch that somebody changed a moment ago, and a stop does not keep it from working.
func TestCheckSeesTheNewestSwitches(t *testing.T) {
	p, file := automated(t)
	var auto []bool
	p.s.doctor = func(_ context.Context, e command.Env, n int) []string {
		auto = append(auto, e.Config.Routes[n].AutoMode)
		return nil
	}
	c, _, _ := p.login("otto@example.com", nil, nil)
	check := func() {
		t.Helper()
		if code, page := p.post(c, "/setup/check", url.Values{"n": {"0"}}); code != 200 || !strings.Contains(page, "No problems found") {
			t.Error(code, page)
		}
	}
	check()
	if err := control.Halt(p.s.log, p.dir, "ada", true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(settings, "    pack: [go]\n", "    pack: [go]\n    auto_mode: true\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	check()
	if !slices.Equal(auto, []bool{false, true}) {
		t.Error("auto mode as the check saw it:", auto)
	}
	if control.Stopped(p.dir) == nil {
		t.Error("the check started the factory again")
	}
}
