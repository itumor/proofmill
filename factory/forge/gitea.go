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
	"strconv"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
)

func init() {
	config.Forges = append(config.Forges, "gitea")
	ports.Register("request", "builtin", New)
}

// New returns the forge of the route's target connection.
func New(e ports.Env) (ports.Forge, error) {
	conn := e.Config.Connections[e.Route.To.Connection]
	token, err := config.Secret(conn.Token)
	if err != nil {
		return nil, err
	}
	switch conn.Type {
	case "gitea":
		return newGitea(conn.URL, token, conn.CAFile)
	}
	return nil, fmt.Errorf("no forge of type %s", conn.Type)
}

type Gitea struct {
	base, token, ca string
	client          *http.Client
}

type pull struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func newGitea(base, token, caFile string) (*Gitea, error) {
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

func (g *Gitea) Remote(repo string) (string, []string, []string) {
	basic := base64.StdEncoding.EncodeToString([]byte("proofmill:" + g.token))
	env := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http." + g.base + "/.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic}
	if g.ca != "" {
		env = append(env, "GIT_SSL_CAINFO="+g.ca)
	}
	return g.base + "/" + repo + ".git", env, []string{g.token, basic}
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
		return fmt.Errorf("%s %s: %w", method, path, ports.ErrNotFound)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (g *Gitea) Base(ctx context.Context, repo string) (string, error) {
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

func (p pull) request() ports.Request {
	return ports.Request{ID: strconv.Itoa(p.Number), URL: p.URL, Head: p.Head.SHA}
}

func (g *Gitea) Find(ctx context.Context, repo, base, branch string) (ports.Request, error) {
	var p pull
	err := g.do(ctx, "GET", "/repos/"+repo+"/pulls/"+url.PathEscape(base)+"/"+url.PathEscape(branch), nil, &p)
	return p.request(), err
}

func (g *Gitea) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	var p pull
	err := g.do(ctx, "POST", "/repos/"+in.Repo+"/pulls",
		map[string]string{"base": in.Base, "head": in.Branch, "title": in.Title, "body": in.Body}, &p)
	return p.request(), err
}

func (g *Gitea) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	return ports.RequestState{}, errors.New("gitea: State is not built yet")
}

func (g *Gitea) Merge(ctx context.Context, repo, id, expectedHead string) error {
	return errors.New("gitea: Merge is not built yet")
}
