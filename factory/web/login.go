package web

import (
	"context"
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/policy"
)

type login struct {
	state, nonce, verifier string
	expires                time.Time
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
	key, l := random(), login{random(), random(), oauth2.GenerateVerifier(), time.Now().Add(loginAge)}
	s.mu.Lock()
	for k, old := range s.logins {
		if time.Now().After(old.expires) {
			delete(s.logins, k)
		}
	}
	for k, old := range s.sessions {
		if time.Now().After(old.expires) {
			delete(s.sessions, k)
		}
	}
	full := len(s.logins) >= maxLogins
	if !full {
		s.logins[key] = l
	}
	s.mu.Unlock()
	if full {
		http.Error(w, "Too many logins are open. Try again in ten minutes.", http.StatusServiceUnavailable)
		return
	}
	http.SetCookie(w, s.cookie("login", key, loginAge))
	http.Redirect(w, r, c.AuthCodeURL(l.state, oidc.Nonce(l.nonce), oauth2.S256ChallengeOption(l.verifier)), http.StatusSeeOther)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	key := s.read(r, "login")
	s.mu.Lock()
	l, ok := s.logins[key]
	delete(s.logins, key) // one try
	s.mu.Unlock()
	refuse := func(why string) {
		// The reason goes to the log only: it may contain text of the caller.
		s.log.Append("panel", "login.refused", "", map[string]string{"reason": why})
		http.Error(w, "The login failed. Go back to the panel and try again.", http.StatusForbidden)
	}
	if !ok || time.Now().After(l.expires) || subtle.ConstantTimeCompare([]byte(l.state), []byte(r.FormValue("state"))) != 1 {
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
	tok, err := c.Exchange(ctx, r.FormValue("code"), oauth2.VerifierOption(l.verifier))
	if err != nil {
		refuse("the provider did not accept the code")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := s.identity(ctx, p, raw, l.nonce)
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
	s.sessions[sid] = session{id, time.Now().Add(sessionAge)}
	s.mu.Unlock()
	http.SetCookie(w, s.cookie("login", "", -time.Second))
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
