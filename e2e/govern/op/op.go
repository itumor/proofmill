// Package op is a small OpenID provider for tests. It logs in whoever the test names and can hand
// out tokens that a correct client must refuse.
package op

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

const Client = "proofmill-panel"

type Provider struct {
	*httptest.Server
	key, wrong *rsa.PrivateKey

	mu     sync.Mutex
	email  string
	claims func(map[string]any)
	sign   func(p *Provider, claims map[string]any) string
	codes  map[string]grant
}

type grant struct{ nonce, challenge, redirect string }

func New() *Provider {
	p := &Provider{codes: map[string]grant{}}
	p.key, _ = rsa.GenerateKey(rand.Reader, 2048)
	p.wrong, _ = rsa.GenerateKey(rand.Reader, 2048)
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256", "HS256", "none"},
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "1",
			"n": b64(p.key.N.Bytes()), "e": b64(big.NewInt(int64(p.key.E)).Bytes())}}})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != Client || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad request", 400)
			return
		}
		b := make([]byte, 16)
		rand.Read(b)
		p.mu.Lock()
		p.codes[b64(b)] = grant{q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")}
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {b64(b)}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		g, ok := p.codes[r.FormValue("code")]
		delete(p.codes, r.FormValue("code"))
		h := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if !ok || b64(h[:]) != g.challenge || r.FormValue("redirect_uri") != g.redirect {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		c := map[string]any{"iss": p.URL, "aud": Client, "sub": "sub-" + p.email, "email": p.email, "email_verified": true,
			"nonce": g.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix()}
		if p.claims != nil {
			p.claims(c)
		}
		sign := RS256
		if p.sign != nil {
			sign = p.sign
		}
		answer(w, map[string]any{"access_token": "test", "token_type": "Bearer", "expires_in": 300, "id_token": sign(p, c)})
	})
	p.Server = httptest.NewServer(mux)
	return p
}

// As sets who logs in next. claims and sign may be nil.
func (p *Provider) As(email string, claims func(map[string]any), sign func(*Provider, map[string]any) string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.email, p.claims, p.sign = email, claims, sign
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func parts(alg string, c map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": alg, "kid": "1", "typ": "JWT"})
	b, _ := json.Marshal(c)
	return b64(h) + "." + b64(b)
}

func rs256(k *rsa.PrivateKey, c map[string]any) string {
	t := parts("RS256", c)
	h := sha256.Sum256([]byte(t))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h[:])
	return t + "." + b64(sig)
}

// RS256 is the correct signature. The others must be refused.
func RS256(p *Provider, c map[string]any) string    { return rs256(p.key, c) }
func WrongKey(p *Provider, c map[string]any) string { return rs256(p.wrong, c) }
func Unsigned(_ *Provider, c map[string]any) string { return parts("none", c) + "." }

// HS256 signs with the public key as if it were a shared secret.
func HS256(p *Provider, c map[string]any) string {
	t := parts("HS256", c)
	m := hmac.New(sha256.New, p.key.N.Bytes())
	m.Write([]byte(t))
	return t + "." + b64(m.Sum(nil))
}

// Changed signs correctly and then swaps the content.
func Changed(p *Provider, c map[string]any) string {
	t := rs256(p.key, c)
	c["email"] = "admin@example.com"
	return parts("RS256", c) + t[strings.LastIndex(t, "."):]
}
