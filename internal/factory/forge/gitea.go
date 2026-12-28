// Package forge talks to the place where code and requests live.
package forge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

var ErrNotFound = errors.New("not found")

type Gitea struct {
	base, token, ca string
	client          *http.Client
}

type Request struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	State  string `json:"state"`
	Body   string `json:"body"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func NewGitea(base, token, caFile string) (*Gitea, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s contains no certificate", caFile)
		}
		t.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	return &Gitea{strings.TrimRight(base, "/"), token, caFile, &http.Client{Transport: t, Timeout: 30 * time.Second}}, nil
}

// CloneURL has no credential in it. GitEnv carries it, so that it is not visible in the process list.
func (g *Gitea) CloneURL(repo string) string { return g.base + "/" + repo + ".git" }

func (g *Gitea) GitEnv() []string {
	basic := base64.StdEncoding.EncodeToString([]byte("proofmill:" + g.token))
	env := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http." + g.base + "/.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}
	if g.ca != "" {
		env = append(env, "GIT_SSL_CAINFO="+g.ca)
	}
	return env
}

func (g *Gitea) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+g.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s %s: %w", method, path, ErrNotFound)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// CanPush checks address, token, repo and write permission, and returns the default branch.
func (g *Gitea) CanPush(ctx context.Context, repo string) (string, error) {
	var r struct {
		DefaultBranch string `json:"default_branch"`
		Permissions   struct {
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if err := g.do(ctx, "GET", "/repos/"+repo, nil, &r); err != nil {
		return "", err
	}
	if !r.Permissions.Push {
		return "", fmt.Errorf("the token may not push to %s", repo)
	}
	return r.DefaultBranch, nil
}

// Find returns the request for a branch, or ErrNotFound.
func (g *Gitea) Find(ctx context.Context, repo, base, branch string) (Request, error) {
	var r Request
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+url.PathEscape(base)+"/"+url.PathEscape(branch), nil, &r)
	return r, err
}

func (g *Gitea) Open(ctx context.Context, repo, base, branch, title, body string) (Request, error) {
	var r Request
	err := g.do(ctx, "POST", "/repos/"+repo+"/pulls",
		map[string]string{"base": base, "head": branch, "title": title, "body": body}, &r)
	return r, err
}
