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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// gap is how many major versions in a row may be missing before the search ends. Some modules left out two or three.
const gap = 4

// atOnce is the number of modules that are looked up at the same time.
const atOnce = 8

// proxy asks the Go module proxies which versions exist. It never asks the server of a module itself, so a
// repo cannot choose where the calls go.
type proxy struct {
	urls    []string
	private string // GONOPROXY: patterns of modules whose names must not leave
	client  *http.Client

	mu    sync.Mutex
	known map[string][]string // the answers so far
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
	if env.GOPROXY == "" {
		env.GOPROXY = "https://proxy.golang.org"
	}
	p := &proxy{private: env.GONOPROXY, client: &http.Client{Timeout: 20 * time.Second}, known: map[string][]string{}}
	for _, one := range strings.FieldsFunc(env.GOPROXY, func(r rune) bool { return r == ',' || r == '|' }) {
		one = strings.TrimSpace(one)
		if one == "off" || one == "direct" {
			break
		}
		if u, err := url.Parse(one); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return nil, errors.New("--latest asks proxies with http or https, and GOPROXY has another entry")
		}
		p.urls = append(p.urls, strings.TrimSuffix(one, "/"))
	}
	if len(p.urls) == 0 {
		return nil, errors.New("--latest needs a module proxy, and GOPROXY names none")
	}
	return p, nil
}

// fill looks up each direct requirement that has no replace. The indirect ones follow the direct ones. The
// first failed call ends it. An error always says that the versions are not complete.
func (p *proxy) fill(ctx context.Context, list []require) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	places := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	for i := range list {
		r := &list[i]
		if r.indirect || r.replaced {
			continue
		}
		if module.MatchPrefixPatterns(p.private, r.path) {
			r.note = "private, not looked up"
			continue
		}
		wg.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			if err := p.look(ctx, r); err != nil {
				r.note = "not looked up"
				stop(fmt.Errorf("the versions are not complete, %s: %w", r.path, err))
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(r require) bool { return r.note == unknown }) {
		return errors.New("the versions are not complete, because the module proxy does not have every module")
	}
	return nil
}

const unknown = "no version known"

func (p *proxy) look(ctx context.Context, r *require) error {
	all, err := p.versions(ctx, r.path)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		r.note = unknown
	}
	prefix, inPath, ok := module.SplitPathVersion(r.path)
	have := module.PathMajorPrefix(inPath) // of a path such as gopkg.in/check.v1, also when its version is v0.0.0 and a date
	if have == "" {
		have = semver.Major(r.version)
	}
	best := r.version
	newerMajor := func(name string, v string) {
		if semver.Compare(v, best) > 0 {
			best, r.major = v, name+" "+v
		}
	}
	for _, v := range all {
		if inPath == "" && semver.Major(v) != have {
			newerMajor(r.path, v)
		} else if semver.Compare(v, r.version) > 0 && (r.newer == "" || semver.Compare(v, r.newer) > 0) {
			r.newer = v
		}
	}
	if !ok {
		return nil
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(have, "v"))
	sep := "/v"
	if strings.HasPrefix(r.path, "gopkg.in/") {
		sep = ".v"
		n++
	} else if !strings.HasSuffix(r.version, "+incompatible") { // that version may have a path of its own now
		n = max(n, 1) + 1
	}
	for missed := 0; missed < gap; n++ {
		next := prefix + sep + strconv.Itoa(n)
		if all, err = p.versions(ctx, next); err != nil {
			return err
		}
		if missed++; len(all) > 0 {
			missed = 0
		}
		for _, v := range all {
			newerMajor(next, v)
		}
	}
	return nil
}

// versions returns the releases of a module, or its newest version when it has no release, or nothing when
// no proxy has the module.
// ponytail: a version that its author took back (retract) still counts; read the go.mod of the newest
// version when that proves to matter.
func (p *proxy) versions(ctx context.Context, name string) ([]string, error) {
	p.mu.Lock()
	all, ok := p.known[name]
	p.mu.Unlock()
	if ok {
		return all, nil
	}
	escaped, err := module.EscapePath(name)
	if err != nil {
		return nil, nil // no proxy has such a name
	}
	for _, u := range p.urls { // the next one is asked only when this one does not have the module, as Go does
		list, err := p.get(ctx, u+"/"+escaped+"/@v/list")
		if err != nil {
			return nil, err
		}
		for v := range strings.FieldsSeq(string(list)) {
			if module.CanonicalVersion(v) == v && semver.Prerelease(v) == "" {
				all = append(all, v)
			}
		}
		if list != nil && len(all) == 0 {
			b, err := p.get(ctx, u+"/"+escaped+"/@latest")
			if err != nil {
				return nil, err
			}
			var info struct{ Version string }
			if b != nil && (json.Unmarshal(b, &info) != nil || info.Version == "" || module.CanonicalVersion(info.Version) != info.Version) {
				return nil, errors.New("the module proxy sent no version")
			}
			if b != nil {
				all = []string{info.Version}
			}
		}
		if len(all) > 0 {
			break
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known[name] = all
	return all, nil
}

// get returns nil when the proxy does not have what was asked for.
func (p *proxy) get(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("the address of the module proxy is wrong")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if u := (*url.Error)(nil); errors.As(err, &u) {
			err = u.Err // the address can hold a password
		}
		return nil, fmt.Errorf("cannot ask the module proxy: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return nil, nil
	default:
		return nil, fmt.Errorf("the module proxy answered %s", Plain(resp.Status))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFile))
	if err != nil {
		return nil, fmt.Errorf("cannot read the answer of the module proxy: %w", err)
	}
	return b, nil // not nil, also when it is empty
}
