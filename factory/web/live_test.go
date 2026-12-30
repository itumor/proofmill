package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itumor/proofmill/e2e/govern/op"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// liveAddress is where the panel listens for a real login. The provider has to know
// http://localhost:8470/callback.
const liveAddress = "127.0.0.1:8470"

// loginLive starts the panel with the variables PROOFMILL_<name>_*, hands its address to visit and
// waits until the person of the variables has logged in.
func loginLive(ctx context.Context, name, dir, listen string, visit func(address string)) error {
	prefix := "PROOFMILL_" + strings.ToUpper(name) + "_"
	person := os.Getenv(prefix + "PERSON")
	login := map[string]string{"issuer": os.Getenv(prefix + "ISSUER"), "client_id": os.Getenv(prefix + "CLIENT_ID"), "claim": os.Getenv("PROOFMILL_LOGIN_CLAIM")}
	if os.Getenv(prefix+"CLIENT_SECRET") != "" {
		login["client_secret"] = "env:" + prefix + "CLIENT_SECRET" // the file never holds the secret
	}
	policy, err := json.Marshal(map[string]any{"version": 1, "login": login, "people": []any{map[string]string{"id": person, "role": "viewer"}}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "policy.yaml"), policy, 0o600); err != nil {
		return err
	}
	l, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		return err
	}
	address := "http://localhost:" + port
	c := &config.Config{Dir: dir, Features: map[string]config.Feature{
		"gates": {On: true, Settings: map[string]any{"on": true, "policy": "policy.yaml"}}, "audit": {On: true}, "sandbox": {On: true}}}
	s, err := newServer(ctx, command.Env{Config: c, Data: dir}, address, false)
	if err != nil {
		return err
	}
	var back atomic.Bool             // the browser came back from the login server
	landed := make(chan struct{}, 1) // and got the page after it
	panel := s.handler()
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/callback" {
			back.Store(true)
			panel.ServeHTTP(w, r)
			return
		}
		panel.ServeHTTP(w, r)
		if back.Load() {
			select {
			case landed <- struct{}{}:
			default:
			}
		}
	})}
	go srv.Serve(l)
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(end)
		srv.Close()
	}()
	visit(address)
	for {
		recs, err := s.log.Records()
		if err != nil {
			return err
		}
		for _, r := range recs {
			var d struct{ Role, Reason string }
			switch r.Action {
			case "login.refused":
				if err := json.Unmarshal(r.Detail, &d); err != nil {
					return err
				}
				return errors.New("the panel refused the login: " + d.Reason)
			case "login":
				if err := json.Unmarshal(r.Detail, &d); err != nil {
					return err
				}
				if r.Actor != person || d.Role != "viewer" {
					return fmt.Errorf("the record names %s as %s, want %s as viewer", r.Actor, d.Role, person)
				}
				select { // the log knows of the login before the browser asks for the page after it
				case <-landed:
				case <-time.After(5 * time.Second):
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("nobody finished a login in time; the page in the browser says what went wrong")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Real login servers. A person logs in with a browser on this machine.
func TestLiveLogin(t *testing.T) {
	for _, name := range []string{"Entra", "Okta", "Google"} {
		t.Run(name, func(t *testing.T) {
			prefix := "PROOFMILL_" + strings.ToUpper(name) + "_"
			var missing []string
			for _, v := range []string{"ISSUER", "CLIENT_ID", "PERSON"} {
				if os.Getenv(prefix+v) == "" {
					missing = append(missing, prefix+v)
				}
			}
			if len(missing) > 0 {
				t.Skipf("UNPROVEN: set %s, and %sCLIENT_SECRET unless the client is public", strings.Join(missing, ", "), prefix)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			if err := loginLive(ctx, name, t.TempDir(), liveAddress, func(address string) {
				t.Logf("open %s in a browser on this machine and log in as %s within 5 minutes", address, os.Getenv(prefix+"PERSON"))
			}); err != nil {
				t.Error(err)
			}
		})
	}
}

// The same test with a login server of our own and a program as the browser.
func TestLiveLoginOnStubs(t *testing.T) {
	p := op.New()
	t.Cleanup(p.Close)
	unverified := func(c map[string]any) { delete(c, "email_verified") } // as Entra does
	for title, c := range map[string]struct {
		name, claim, person string
		claims              func(map[string]any)
		wrong               string
	}{
		"address":             {"Google", "", "vera@example.com", nil, ""},
		"sub":                 {"Entra", "sub", "sub-vera@example.com", unverified, ""},
		"address not checked": {"Entra", "", "vera@example.com", unverified, "did not verify the address"},
		"somebody else":       {"Okta", "", "otto@example.com", nil, "no role for vera@example.com"},
		"nobody comes":        {"Okta", "", "vera@example.com", nil, "in time"},
	} {
		t.Run(title, func(t *testing.T) {
			prefix := "PROOFMILL_" + strings.ToUpper(c.name) + "_"
			for k, v := range map[string]string{prefix + "ISSUER": p.URL, prefix + "CLIENT_ID": op.Client, prefix + "CLIENT_SECRET": "a-fake-" + "secret", prefix + "PERSON": c.person, "PROOFMILL_LOGIN_CLAIM": c.claim} {
				t.Setenv(k, v)
			}
			p.As("vera@example.com", c.claims, nil)
			wait := 20 * time.Second
			if title == "nobody comes" {
				wait = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			dir, page := t.TempDir(), make(chan int, 1)
			err := loginLive(ctx, c.name, dir, "127.0.0.1:0", func(address string) {
				if title == "nobody comes" {
					return
				}
				go func() {
					jar, _ := cookiejar.New(nil)
					code := 0
					slow := func(r *http.Request, _ []*http.Request) error { // the login is in the log before the page is asked for
						if r.URL.Path == "/" {
							time.Sleep(300 * time.Millisecond)
						}
						return nil
					}
					if resp, err := (&http.Client{Jar: jar, CheckRedirect: slow}).Get(address); err == nil {
						resp.Body.Close()
						code = resp.StatusCode
					}
					page <- code
				}()
			})
			if c.wrong == "" && err != nil || c.wrong != "" && (err == nil || !strings.Contains(err.Error(), c.wrong)) {
				t.Errorf("want %q: %v", c.wrong, err)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "policy.yaml")); err != nil || strings.Contains(string(b), "a-fake-secret") {
				t.Error("the policy file holds the secret, or it is missing:", err)
			}
			if c.wrong == "" {
				if code := <-page; code != http.StatusOK {
					t.Error("the page after the login:", code)
				}
			}
		})
	}
}
