package upgrades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// maxMajors ends the search for new major versions of a module that seems to have one after the other.
const maxMajors = 50

// proxy asks a Go module proxy which versions exist. It never asks the server of a module itself, so a repo
// cannot choose where the calls go.
type proxy struct {
	url     string
	private string // GONOPROXY: patterns of modules whose names must not leave
	client  *http.Client
	known   map[string]string // the answers so far, "" for a module that the proxy does not have
}

// findProxy takes the settings that Go itself uses on this machine, also those of go env -w.
func findProxy(ctx context.Context) (*proxy, error) {
	env := struct{ GOPROXY, GONOPROXY string }{os.Getenv("GOPROXY"), os.Getenv("GONOPROXY")}
	if env.GONOPROXY == "" {
		env.GONOPROXY = os.Getenv("GOPRIVATE")
	}
	if bin, err := exec.LookPath("go"); !errors.Is(err, exec.ErrNotFound) {
		if err != nil {
			return nil, err
		}
		// At the root folder, because a version manager would let a file of the repo choose the program.
		cmd := exec.CommandContext(ctx, bin, "env", "-json", "GOPROXY", "GONOPROXY")
		cmd.Dir = "/"
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
		out, err := cmd.Output()
		if err == nil {
			err = json.Unmarshal(out, &env)
		}
		if err != nil { // without the answer a private name could leave
			return nil, fmt.Errorf("cannot read the proxy settings of Go: %w", err)
		}
	}
	first := "https://proxy.golang.org"
	if env.GOPROXY != "" {
		first = strings.TrimSpace(strings.FieldsFunc(env.GOPROXY+",", func(r rune) bool { return r == ',' || r == '|' })[0])
	}
	if u, err := url.Parse(first); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("--latest needs a module proxy, and the first entry of GOPROXY is no address of one")
	}
	return &proxy{url: strings.TrimSuffix(first, "/"), private: env.GONOPROXY,
		client: &http.Client{Timeout: 20 * time.Second}, known: map[string]string{}}, nil
}

// fill looks up each direct requirement that has no replace. The indirect ones follow the direct ones.
// It stops at the first failed call, and then the error says that the list is not complete.
func (p *proxy) fill(ctx context.Context, list []require) error {
	for i := range list {
		r := &list[i]
		if r.indirect || r.replaced || module.MatchPrefixPatterns(p.private, r.path) {
			continue
		}
		if err := p.look(ctx, r); err != nil {
			return fmt.Errorf("the versions are not complete, %s: %w", Plain(r.path), err)
		}
	}
	return nil
}

func (p *proxy) look(ctx context.Context, r *require) error {
	v, err := p.latest(ctx, r.path)
	if err != nil {
		return err
	}
	if semver.Compare(v, r.version) > 0 { // "" is below every version
		if semver.Major(v) == semver.Major(r.version) {
			r.newer = v
		} else {
			r.major = r.path + " " + v
		}
	}
	prefix, _, ok := module.SplitPathVersion(r.path)
	if !ok {
		return nil
	}
	sep := "/v"
	if strings.HasPrefix(r.path, "gopkg.in/") {
		sep = ".v"
	}
	have, _ := strconv.Atoi(strings.TrimPrefix(semver.Major(r.version), "v"))
	for n := max(have, 1) + 1; n <= have+maxMajors; n++ {
		next := prefix + sep + strconv.Itoa(n)
		if v, err = p.latest(ctx, next); err != nil || v == "" {
			return err
		}
		r.major = next + " " + v
	}
	return nil
}

// latest returns the newest version of a module, or "" when the proxy does not have the module.
// ponytail: a version that its author took back (retract) still counts; read the go.mod of the newest
// version when that proves to matter.
func (p *proxy) latest(ctx context.Context, name string) (string, error) {
	if v, ok := p.known[name]; ok {
		return v, nil
	}
	escaped, err := module.EscapePath(name) // refuses everything that is no module path
	if err != nil {
		return "", nil // such a name exists on no proxy
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url+"/"+escaped+"/@latest", nil)
	if err != nil {
		return "", errors.New("the address of the module proxy is wrong")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err // the address can hold a password
		}
		return "", fmt.Errorf("cannot ask the module proxy: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("cannot read the answer of the module proxy: %w", err)
	}
	var info struct{ Version string }
	switch resp.StatusCode {
	case http.StatusOK:
		if json.Unmarshal(b, &info) != nil || module.CanonicalVersion(info.Version) != info.Version || info.Version == "" {
			return "", errors.New("the module proxy sent no version")
		}
	case http.StatusNotFound, http.StatusGone:
	default:
		return "", fmt.Errorf("the module proxy answered %s", Plain(resp.Status))
	}
	p.known[name] = info.Version
	return info.Version, nil
}
