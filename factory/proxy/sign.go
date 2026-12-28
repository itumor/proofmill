package proxy

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	io.WriteString(h, s)
	return h.Sum(nil)
}

// awsEscape is the URI encoding of Signature Version 4: only unreserved characters stay.
func awsEscape(s string, keepSlash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || keepSlash && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// signAWS adds Signature Version 4 to r. Every header that r has is signed.
func signAWS(r *http.Request, body []byte, accessKey, secretKey, session, region, service string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	r.Header.Set("X-Amz-Date", stamp)
	if session != "" {
		r.Header.Set("X-Amz-Security-Token", session)
	}
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	headers := map[string]string{"host": host}
	for k, v := range r.Header {
		clean := make([]string, len(v))
		for i := range v {
			clean[i] = strings.Join(strings.Fields(v[i]), " ")
		}
		headers[strings.ToLower(k)] = strings.Join(clean, ",")
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	slices.Sort(names)
	var canonical strings.Builder
	for _, k := range names {
		canonical.WriteString(k + ":" + headers[k] + "\n")
	}
	var query []string
	for k, vs := range r.URL.Query() {
		for _, v := range vs {
			query = append(query, awsEscape(k, false)+"="+awsEscape(v, false))
		}
	}
	slices.Sort(query)
	path := r.URL.EscapedPath() // encoded once on the wire, and once more here
	if path == "" {
		path = "/"
	}
	signed := strings.Join(names, ";")
	request := strings.Join([]string{r.Method, awsEscape(path, true), strings.Join(query, "&"), canonical.String(), signed, sum(body)}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	key := mac(mac(mac(mac([]byte("AWS4"+secretKey), day), region), service), "aws4_request")
	signature := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+sum([]byte(request))))
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+signature)
}

// google trades a service account key for short access tokens. A plain access token is used as it is.
type google struct {
	key    string
	client *http.Client

	mu    sync.Mutex
	token string
	until time.Time
}

type serviceAccount struct {
	Email    string `json:"client_email"`
	Key      string `json:"private_key"`
	KeyID    string `json:"private_key_id"`
	TokenURL string `json:"token_uri"`
}

func (g *google) access(ctx context.Context, now time.Time) (string, error) {
	if !strings.HasPrefix(strings.TrimSpace(g.key), "{") {
		return g.key, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token != "" && now.Before(g.until) {
		return g.token, nil
	}
	var a serviceAccount
	if json.Unmarshal([]byte(g.key), &a) != nil {
		return "", errors.New("the service account key is not valid JSON")
	}
	if a.TokenURL == "" {
		a.TokenURL = "https://oauth2.googleapis.com/token"
	}
	assertion, err := a.jwt(now)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, "POST", a.TokenURL, bytes.NewReader([]byte(form.Encode())))
	if err != nil {
		return "", errors.New("the service account key has no valid token_uri")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return "", errors.New("the Google token server does not answer")
	}
	defer resp.Body.Close()
	var out struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || resp.StatusCode != 200 || out.Token == "" {
		return "", fmt.Errorf("the Google token server refused the key with status %d", resp.StatusCode)
	}
	g.token, g.until = out.Token, now.Add(time.Duration(out.Expires)*time.Second-time.Minute)
	return g.token, nil
}

func (a serviceAccount) jwt(now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(a.Key))
	if block == nil {
		return "", errors.New("the service account key holds no private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return "", errors.New("the service account key holds no RSA key")
	}
	part := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	text := part(map[string]string{"alg": "RS256", "typ": "JWT", "kid": a.KeyID}) + "." + part(map[string]any{
		"iss": a.Email, "scope": "https://www.googleapis.com/auth/cloud-platform", "aud": a.TokenURL, "iat": now.Unix(), "exp": now.Unix() + 3600})
	digest := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("cannot sign with the service account key")
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
