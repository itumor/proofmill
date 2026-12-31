package web

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/policy"
)

// login is an unfinished login. It lives in a signed cookie of the browser and not here, so that
// visitors who never finish one cannot fill the memory or lock others out.
type login struct {
	State, Nonce, Verifier string
	Expires                int64
	Return                 string // the page to show after it
}

// full reports whether the provider was asked. Before that the cookie only carries Return from the
// refused page to /login, and it must never pass for a login.
func (l login) full() bool { return l.State != "" && l.Nonce != "" && l.Verifier != "" }

// maxReturn keeps the sealed cookie below the 4096 bytes that every browser accepts.
const maxReturn = 2048

// inside returns page when it is a path of the panel itself that fits in the cookie, and else "/".
// Browsers read a backslash as a slash and drop control characters, so neither may be in it.
func inside(page string) string {
	u, err := url.Parse(page)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(page, "/") || strings.HasPrefix(page, "//") ||
		strings.Contains(page, `\`) || strings.ContainsFunc(page, unicode.IsControl) {
		return "/"
	}
	if b, err := json.Marshal(page); err != nil || len(b) > maxReturn { // the size in the cookie: JSON writes & as six bytes
		return "/"
	}
	return page
}

// background reports whether a script sent the request and not a person who opens a page. Browsers
// that do not send Sec-Fetch-Mode still ask for text/html only when they open one.
func background(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode != "navigate"
	}
	return r.Header.Get("Accept") == "*/*"
}

// toLogin sends a visitor to the login, which ends on the page that was asked for. The script of an
// open page asks too, every few seconds, and must not replace the cookie of a login under way.
func (s *server) toLogin(w http.ResponseWriter, r *http.Request) {
	if !s.local && !background(r) {
		l := login{Return: inside(r.URL.RequestURI()), Expires: time.Now().Add(askedAge).Unix()}
		http.SetCookie(w, s.cookie("login", s.seal(l), askedAge))
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *server) mac(b []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write(b)
	return m.Sum(nil)
}

func (s *server) seal(l login) string {
	b, _ := json.Marshal(l)
	return base64.RawURLEncoding.EncodeToString(append(s.mac(b), b...))
}

func (s *server) unseal(v string) (l login, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(b) < sha256.Size || !hmac.Equal(b[:sha256.Size], s.mac(b[sha256.Size:])) {
		return l, false
	}
	return l, json.Unmarshal(b[sha256.Size:], &l) == nil && time.Now().Unix() < l.Expires
}

func (s *server) cookie(name, value string, age time.Duration) *http.Cookie {
	if port := s.public.Port(); port != "" {
		name += "-" + port // a browser sends the cookies of one port to every other port of the same host
	}
	c := &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: int(age.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if s.public.Scheme == "https" {
		c.Name, c.Secure = "__Host-"+name, true
	}
	return c
}

func (s *server) read(r *http.Request, name string) string {
	c, err := r.Cookie(s.cookie(name, "", 0).Name)
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *server) session(r *http.Request) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ses, ok := s.sessions[s.read(r, "session")]
	return ses, ok && time.Now().Before(ses.expires)
}

func (s *server) oauth(p *policy.File) (*oauth2.Config, error) {
	c := &oauth2.Config{ClientID: p.Login.ClientID, Endpoint: s.provider.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "email"},
		RedirectURL: s.public.Scheme + "://" + s.public.Host + "/callback"}
	var err error
	if p.Login.ClientSecret != "" {
		c.ClientSecret, err = config.Secret(p.Login.ClientSecret)
	}
	return c, err
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if s.local {
		s.say(w, http.StatusUnauthorized, "Open the link that the panel printed in the terminal. If it was used already, start the panel again.")
		return
	}
	p, err := s.policy()
	if err != nil {
		s.fail(w, err)
		return
	}
	if p.Login.Issuer == "" || s.provider == nil {
		s.loginPage(w, r, p)
		return
	}
	c, err := s.oauth(p)
	if err != nil {
		s.fail(w, err)
		return
	}
	l := login{State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(), Expires: time.Now().Add(loginAge).Unix(), Return: "/"}
	// The page of an older login that was not finished does not count: this may be a direct visit.
	if asked, ok := s.unseal(s.read(r, "login")); ok && !asked.full() {
		l.Return = inside(asked.Return)
	}
	http.SetCookie(w, s.cookie("login", s.seal(l), loginAge))
	http.Redirect(w, r, c.AuthCodeURL(l.State, oidc.Nonce(l.Nonce), oauth2.S256ChallengeOption(l.Verifier)), http.StatusSeeOther)
}

// enterOnce is the login of --local. Whoever can read the terminal of the panel could change the
// files of the factory too, so the word in it is enough. It works once: links stay in a history.
func (s *server) enterOnce(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ok := s.local && s.enter != "" && subtle.ConstantTimeCompare([]byte(r.FormValue("word")), []byte(s.enter)) == 1
	if ok {
		s.enter = ""
	}
	s.mu.Unlock()
	if !ok {
		s.say(w, http.StatusForbidden, "This link does not work, or it was used already.")
		return
	}
	id := cmp.Or(s.env.Actor, "local")
	if _, err := s.log.Append(id, "login", "", map[string]string{"role": "admin", "policy": "local"}); err != nil {
		s.fail(w, err)
		return
	}
	s.remember(w, session{id: id, expires: time.Now().Add(sessionAge)})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	if s.provider == nil {
		s.say(w, http.StatusNotFound, "This panel has no login server.")
		return
	}
	l, ok := s.unseal(s.read(r, "login"))
	http.SetCookie(w, s.cookie("login", "", -time.Second)) // one try
	refuse := func(why string) {
		// The reason goes to the log only: it may contain text of the caller.
		s.log.Append("panel", "login.refused", "", map[string]string{"reason": why})
		s.say(w, http.StatusForbidden, "The login failed. Go back to the panel and try again.")
	}
	if !ok || !l.full() || subtle.ConstantTimeCompare([]byte(l.State), []byte(r.FormValue("state"))) != 1 {
		s.say(w, http.StatusForbidden, "This login was not started here, or it is too old.")
		return
	}
	p, err := s.policy()
	if err != nil {
		s.fail(w, err)
		return
	}
	c, err := s.oauth(p)
	if err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	tok, err := c.Exchange(ctx, r.FormValue("code"), oauth2.VerifierOption(l.Verifier))
	if err != nil {
		// Not recorded: anybody can send a wrong code, and the log only grows.
		s.say(w, http.StatusForbidden, "The provider did not accept this login. Try again.")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := s.identity(ctx, p, raw, l.Nonce)
	if err != nil {
		refuse(err.Error())
		return
	}
	who, ok := p.LoginOf(id)
	if !ok {
		refuse("no role for " + id)
		return
	}
	if _, err := s.log.Append(who.ID, "login", "", map[string]string{"role": who.Role, "policy": p.ID}); err != nil {
		s.fail(w, err)
		return
	}
	s.remember(w, session{id: id, issuer: p.Login.Issuer, claim: p.Login.Claim, expires: time.Now().Add(sessionAge)})
	http.Redirect(w, r, inside(l.Return), http.StatusSeeOther)
}

func (s *server) remember(w http.ResponseWriter, one session) {
	sid := random()
	s.mu.Lock()
	for k, old := range s.sessions {
		if time.Now().After(old.expires) {
			delete(s.sessions, k)
		}
	}
	s.sessions[sid] = one
	s.mu.Unlock()
	http.SetCookie(w, s.cookie("session", sid, sessionAge))
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	s.forget(r)
	http.SetCookie(w, s.cookie("session", "", -time.Second))
	s.say(w, http.StatusOK, "You are logged out.")
}

func (s *server) forget(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, s.read(r, "session"))
}
