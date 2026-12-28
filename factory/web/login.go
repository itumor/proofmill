package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/policy"
)

// login is an unfinished login. It lives in a signed cookie of the browser and not here, so that
// visitors who never finish one cannot fill the memory or lock others out.
type login struct {
	State, Nonce, Verifier string
	Expires                int64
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
	l := login{random(), random(), oauth2.GenerateVerifier(), time.Now().Add(loginAge).Unix()}
	http.SetCookie(w, s.cookie("login", s.seal(l), loginAge))
	http.Redirect(w, r, c.AuthCodeURL(l.State, oidc.Nonce(l.Nonce), oauth2.S256ChallengeOption(l.Verifier)), http.StatusSeeOther)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	l, ok := s.unseal(s.read(r, "login"))
	http.SetCookie(w, s.cookie("login", "", -time.Second)) // one try
	refuse := func(why string) {
		// The reason goes to the log only: it may contain text of the caller.
		s.log.Append("panel", "login.refused", "", map[string]string{"reason": why})
		http.Error(w, "The login failed. Go back to the panel and try again.", http.StatusForbidden)
	}
	if !ok || subtle.ConstantTimeCompare([]byte(l.State), []byte(r.FormValue("state"))) != 1 {
		http.Error(w, "This login was not started here, or it is too old.", http.StatusForbidden)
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
		http.Error(w, "The provider did not accept this login. Try again.", http.StatusForbidden)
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
	sid := random()
	s.mu.Lock()
	for k, old := range s.sessions {
		if time.Now().After(old.expires) {
			delete(s.sessions, k)
		}
	}
	s.sessions[sid] = session{id, p.Login.Issuer, time.Now().Add(sessionAge)}
	s.mu.Unlock()
	http.SetCookie(w, s.cookie("session", sid, sessionAge))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	delete(s.sessions, s.read(r, "session"))
	s.mu.Unlock()
	http.SetCookie(w, s.cookie("session", "", -time.Second))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("You are logged out.\n"))
}
