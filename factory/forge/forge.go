// Package forge talks to the place where code and requests live (feature 5).
package forge

import (
	"bytes"
	"cmp"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

func init() {
	config.Forges = append(config.Forges, "gitea", "github", "gitlab")
	ports.Register("request", "builtin", New)
}

// New returns the forge of the route's target connection.
func New(e ports.Env) (ports.Forge, error) {
	conn := e.Config.Connections[e.Route.To.Connection]
	token, err := config.Secret(conn.Token)
	if err != nil {
		return nil, err
	}
	web := sameHost(strings.TrimRight(conn.URL, "/"))
	c, err := newClient(token, conn.CAFile)
	if err != nil {
		return nil, err
	}
	if conn.Approver != "" {
		if c.approver, err = config.Secret(conn.Approver); err != nil {
			return nil, fmt.Errorf("the second account: %w", err)
		}
	}
	var k kind
	switch conn.Type {
	case "gitea":
		c.web, c.api, c.auth, c.gitUser = web, web+"/api/v1", "token "+token, "proofmill"
		k = gitea{c}
	case "gitlab":
		if web == "" {
			web = "https://gitlab.com"
		}
		c.web, c.api, c.auth, c.gitUser = web, web+"/api/v4", "Bearer "+token, "oauth2"
		k = gitlab{c}
	case "github":
		c.web, c.api, c.auth, c.gitUser = web, web+"/api/v3", "Bearer "+token, "x-access-token"
		if web == "" || web == "https://github.com" {
			c.web, c.api = "https://github.com", "https://api.github.com"
		}
		k = github{c}
	default:
		return nil, fmt.Errorf("no forge of type %s", conn.Type)
	}
	if c.web == "" {
		return nil, fmt.Errorf("connection %s needs a url", e.Route.To.Connection)
	}
	return &Forge{client: c, kind: k, wait: time.Second}, nil
}

// kind is what differs between the products. Every rule that protects the user is in Forge.
type kind interface {
	Base(ctx context.Context, repo string) (string, error)
	// find lists the requests of a branch of repo itself. Requests from forks must not appear.
	find(ctx context.Context, repo, base, branch string) ([]request, error)
	// opened lists the open requests that come from a branch of repo itself. The CI may be missing in it.
	opened(ctx context.Context, repo string) ([]request, error)
	open(ctx context.Context, in ports.OpenIn) (request, error)
	get(ctx context.Context, repo, id string) (request, error)
	// ci needs r.Head only, except on GitLab. Besides the four states it can say "canceled". names has
	// every check that is there, whatever it says.
	ci(ctx context.Context, repo string, r request) (state, log string, names []string, err error)
	// reviews returns people with write access who approved exactly this head, and everybody who asked
	// for changes, on whatever commit, and did not take it back.
	reviews(ctx context.Context, repo string, r request) (approved, against []string, err error)
	// mayWrite reports whether an account may push to repo today.
	mayWrite(ctx context.Context, repo, login string) (bool, error)
	// approve gives an approving review with the rights of c, for exactly this head.
	approve(ctx context.Context, c *client, repo string, r request) error
	// merge must let the forge itself compare the head, so that a push in between is caught.
	merge(ctx context.Context, repo, id, head string) error
	// comments is the address in the API of the comments on a request. paged says that the list comes in pages.
	comments(repo, id string) (address string, paged bool)
	// path is the part of a request's address between the repo and the number.
	path() string
}

type request struct {
	ports.Request
	state   string // open, merged, closed
	body    string
	draft   bool
	settled bool // the forge has finished its own calculation for this head
	landing ports.Landing
	raw     any

	conflict bool
	by       string // who merged it
	base     string // the branch that it merges into
	author   string
	title    string
	branch   string // that it comes from
	barred   string // why the rules of the forge do not allow the merge now
}

// Forge implements ports.Forge.
type Forge struct {
	*client
	kind
	wait time.Duration

	second string   // the name of the second account, once somebody asked for it
	seen   sync.Map // the last ports.RequestState of each request that State gave, by repo and number
}

var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// Find returns the open request of a branch, or else the newest one. A merged or closed request
// counts too, because its ticket was already worked on.
func (f *Forge) Find(ctx context.Context, repo, base, branch string) (ports.Request, error) {
	list, err := f.kind.find(ctx, repo, base, branch)
	if err != nil {
		return ports.Request{}, err
	}
	if len(list) == 0 {
		return ports.Request{}, ports.ErrNotFound
	}
	best := list[0]
	for _, r := range list {
		if r.state == "open" {
			best = r
			break
		}
	}
	return best.Request, nil
}

const mergeFirst = "Merge first: "

// Open opens the request. Titles and bodies are cut to what all forges accept.
func (f *Forge) Open(ctx context.Context, in ports.OpenIn) (ports.Request, error) {
	if utf8.RuneCountInString(in.Title) > 240 {
		in.Title = string([]rune(in.Title)[:239]) + "…"
	}
	written := dependsOn(in.Body)
	if slices.ContainsFunc(in.DependsOn, func(d string) bool { return !slices.Contains(written, d) }) {
		if !strings.Contains(in.Body, "Patch SHA-256") { // the order is read below it only
			in.Body += "\nPatch SHA-256: `" + cmp.Or(in.PatchSHA256, "not given") + "`\n"
		}
		in.Body += "\n" + mergeFirst + strings.Join(in.DependsOn, ", ") + "\n"
	}
	in.Body = short(in.Body, 60_000)
	r, err := f.kind.open(ctx, in)
	// GitLab learns about a push in a background job, which can lag. It created nothing so far.
	for i := 0; i < 60 && err != nil && strings.Contains(err.Error(), "source_branch:[does not exist]"); i++ {
		if perr := f.pause(ctx); perr != nil {
			return ports.Request{}, perr
		}
		r, err = f.kind.open(ctx, in)
	}
	if err != nil {
		return ports.Request{}, err
	}
	r, err = f.withHead(ctx, in.Repo, r)
	return r.Request, err
}

// withHead waits for the head commit, which GitLab adds a moment after a request is opened.
func (f *Forge) withHead(ctx context.Context, repo string, r request) (request, error) {
	var err error
	for i := 0; !fullSHA.MatchString(r.Head); i++ {
		if i == 30 {
			return request{}, fmt.Errorf("%s has no head commit", r.URL)
		}
		if err = f.pause(ctx); err == nil {
			r, err = f.kind.get(ctx, repo, r.ID)
		}
		if err != nil {
			return request{}, err
		}
	}
	return r, nil
}

// short keeps the start and the end of a long body. What is left is shown literally, because a cut
// inside a code block would bring untrusted text to life.
func short(body string, limit int) string {
	if len(body) <= limit {
		return body
	}
	last := ""
	if d := dependsOn(body); len(d) > 0 {
		last = "\n" + mergeFirst + strings.Join(d, ", ") + "\n"
	}
	half := limit/2 - 2000
	text := strings.ToValidUTF8(body[:half]+"\n\n[cut: the text was too long]\n\n"+body[len(body)-half:], "")
	return "```text\n" + strings.ReplaceAll(text, "```", "'''") + "\n```\n" + last
}

// dependsOn reads the merge order from a body. The router writes it after the patch hash, and people
// and bots may add text below. Every such line counts, so that no text can hide the real one. At
// worst a text asks for one more request to be merged first.
func dependsOn(body string) (list []string) {
	body = body[max(strings.Index(body, "Patch SHA-256"), 0):]
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r", ""), "\n") {
		if some, ok := strings.CutPrefix(line, mergeFirst); ok {
			for _, link := range strings.Split(strings.TrimSpace(some), ", ") {
				if !slices.Contains(list, link) {
					list = append(list, link)
				}
			}
		}
	}
	return list
}

func (f *Forge) State(ctx context.Context, repo, id string) (ports.RequestState, error) {
	r, err := f.get(ctx, repo, id)
	if err == nil {
		r, err = f.withHead(ctx, repo, r)
	}
	if err != nil {
		return ports.RequestState{}, err
	}
	// Gitea says the same while it still compares the branches, so a conflict needs a second answer.
	if r.state == "open" && r.conflict {
		if err := f.pause(ctx); err != nil {
			return ports.RequestState{}, err
		}
		if r, err = f.get(ctx, repo, id); err != nil {
			return ports.RequestState{}, err
		}
	}
	s := ports.RequestState{State: r.state, Head: r.Head, Approvals: []string{}, Conflict: r.state == "open" && r.conflict, Base: r.base}
	if r.state == "open" {
		s.Barred = r.barred
	}
	if r.state == "merged" {
		s.MergedAt = r.landing.At
		if !strings.Contains(r.by, "@") { // some servers use the address as the login
			s.MergedBy = r.by
		}
	}
	known := s
	known.Approvals = nil
	if s.CI, s.CILog, s.Checks, err = f.ci(ctx, repo, r); err != nil { // open or merged is known all the same
		return known, err
	}
	if s.CI == "canceled" { // nothing was proven
		s.CI, s.CILog = "failed", "canceled before the end\n"+s.CILog
	}
	s.CILog = f.clean(s.CILog)
	people, against, err := f.reviews(ctx, repo, r)
	if err != nil {
		return ports.RequestState{}, err
	}
	for _, name := range people {
		if f.approver == "" || name != f.approving(ctx) { // the factory itself is no person
			s.Approvals = append(s.Approvals, name)
		}
	}
	s.Against = against
	f.seen.Store(repo+" "+id, s)
	return s, nil
}

// CommitCI returns the CI result of a commit, for example on main after a merge, and an address to
// look at. A canceled run is "none": often a newer push stopped it, and nobody may be blamed for it.
func (f *Forge) CommitCI(ctx context.Context, repo, commit string) (state, link string, err error) {
	state, link, _, err = f.judged(ctx, repo, commit)
	return state, link, err
}

// CommitLog returns the end of the log of the checks that failed for a commit.
func (f *Forge) CommitLog(ctx context.Context, repo, commit string) (string, error) {
	_, _, log, err := f.judged(ctx, repo, commit)
	if g, ok := f.kind.(github); ok && err == nil && log != "" {
		log = f.clean(log + g.jobLogs(ctx, repo, commit))
	}
	return log, err
}

func (f *Forge) judged(ctx context.Context, repo, commit string) (state, link, log string, err error) {
	if !fullSHA.MatchString(commit) {
		return "", "", "", fmt.Errorf("%q is not a full commit id", commit)
	}
	link = f.web + "/" + repo + "/commit/" + commit
	r := request{Request: ports.Request{Head: commit}}
	if g, ok := f.kind.(gitlab); ok {
		if r, link, err = g.commit(ctx, repo, commit); err != nil {
			return "", "", "", err
		}
	}
	state, log, _, err = f.ci(ctx, repo, r)
	if state == "canceled" {
		state = "none"
	}
	return state, link, f.clean(log), err
}

// Landed says how a request came to its base branch.
func (f *Forge) Landed(ctx context.Context, repo, id string) (ports.Landing, error) {
	r, err := f.get(ctx, repo, id)
	l := r.landing
	l.State, l.Head = r.state, r.Head
	if l.State != "merged" { // GitHub names the commit of a trial merge while a request is open
		l.Commit, l.At = "", time.Time{}
	}
	return l, err
}

func (f *Forge) get(ctx context.Context, repo, id string) (request, error) {
	if n, err := strconv.Atoi(id); err != nil || n < 1 {
		return request{}, fmt.Errorf("%q is not the number of a request", id)
	}
	return f.kind.get(ctx, repo, id)
}

// Merge refuses unless the request is open, its head is the judged commit, and every request that
// must merge first is merged. The forge can make it wait. Then what the caller judged is old, so Merge asks again.
func (f *Forge) Merge(ctx context.Context, repo, id, expectedHead string) error {
	// An empty head would tell GitLab and GitHub to merge whatever is there.
	if !fullSHA.MatchString(expectedHead) {
		return ports.Refused(errors.New("merge refused: the judged head is not a full commit id"))
	}
	patient := ctx
	ctx = context.WithValue(ctx, atOnce{}, true) // a wait for a busy forge would make the checks old without a word
	r, err := f.get(ctx, repo, id)
	if err != nil {
		return said(err)
	}
	for _, link := range dependsOn(r.body) {
		drepo, did, err := f.locate(link)
		if err != nil {
			return ports.Refused(fmt.Errorf("merge refused: %w", err))
		}
		d, err := f.get(ctx, drepo, did)
		if err != nil {
			return said(err)
		}
		if d.state != "merged" {
			return ports.Refused(fmt.Errorf("merge refused: %s must merge first and is %s", link, d.state))
		}
	}
	var before ports.RequestState // empty when nobody asked, so every check is a new one
	if v, ok := f.seen.Load(repo + " " + id); ok {
		before = v.(ports.RequestState)
	}
	for i := 0; ; i++ {
		if r.state != "open" {
			return ports.Refused(fmt.Errorf("merge refused: the request is %s", r.state))
		}
		if r.draft {
			return ports.Refused(errors.New("merge refused: the request is a draft"))
		}
		if r.Head != expectedHead {
			return ports.Refused(fmt.Errorf("merge refused: the head is %s, the judged one was %s", r.Head, expectedHead))
		}
		if r.settled {
			if r.barred != "" { // GitHub lets the token of an admin merge all the same
				return ports.Refused(errors.New("merge refused: " + r.barred))
			}
			if i > 0 {
				if err := f.still(ctx, repo, id, expectedHead, before); err != nil {
					return ports.NotAsked(fmt.Errorf("not merged after a wait for the forge: %w", err))
				}
			}
			if err := ctx.Err(); err != nil {
				return said(err)
			}
			// From here on nobody may hang up. Gitea stops its own push when the caller is gone: then the change is in
			// the target branch, the request stays open, and Gitea refuses it for ever. The client has its own time limit.
			err := f.merge(context.WithoutCancel(ctx), repo, id, expectedHead)
			var h *httpError
			if err != nil && (!errors.As(err, &h) || h.code >= 500) { // no clear answer, for example a lost connection
				if now, again := f.get(context.WithoutCancel(patient), repo, id); again == nil && now.state == "merged" && now.Head == expectedHead {
					return nil
				}
			}
			// 405 also means "still calculating" on Gitea. The head is compared again each time.
			if err == nil || !errors.As(err, &h) || h.code != http.StatusMethodNotAllowed || i >= 10 {
				if h != nil && h.code == http.StatusMethodNotAllowed && strings.Contains(strings.ToLower(h.text), "try again later") {
					h.busy = true // Gitea has not finished its own merge check, which says nothing about the request
				}
				return said(err)
			}
		} else if i >= 60 {
			return ports.Refused(errors.New("merge refused: the forge did not finish its own merge check"))
		}
		if err := f.pause(ctx); err != nil {
			return said(err)
		}
		if r, err = f.get(ctx, repo, id); err != nil {
			return said(err)
		}
	}
}

// still returns what changed since before and speaks against a merge. It is no refusal of the forge.
func (f *Forge) still(ctx context.Context, repo, id, head string, before ports.RequestState) error {
	now, err := f.State(ctx, repo, id)
	if err != nil {
		return fmt.Errorf("the checks cannot be read again: %w", err)
	}
	changed := slices.DeleteFunc(slices.Concat(before.Checks, now.Checks), func(name string) bool {
		return slices.Contains(before.Checks, name) && slices.Contains(now.Checks, name)
	})
	switch {
	case now.State != "open" || now.Head != head:
		return errors.New("somebody changed the request")
	case before.Base != "" && now.Base != before.Base:
		return errors.New("the target branch is " + now.Base + " now")
	case len(now.Against) > 0:
		return errors.New(strings.Join(now.Against, ", ") + " asked for changes")
	case now.CI != "passed" && (now.CI != "none" || before.CI == "passed"):
		return errors.New("the CI is " + now.CI)
	case len(changed) > 0:
		return errors.New("these checks are new or gone: " + strings.Join(changed, ", "))
	}
	return nil
}

// said marks what a forge answered about a request. A forge that is away or busy says nothing about it.
func said(err error) error {
	var h *httpError
	switch {
	case err == nil || errors.Is(err, ports.ErrRefused):
		return err
	case errors.Is(err, ports.ErrNotFound), errors.As(err, &h) && h.code/100 == 4 && h.code != http.StatusRequestTimeout && !h.busy:
		return ports.Refused(err)
	}
	return fmt.Errorf("the forge did not answer: %w", err)
}

func (f *Forge) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(f.wait):
		return nil
	}
}

// locate turns the address of a request on this forge into repo and number.
func (f *Forge) locate(link string) (repo, id string, err error) {
	rest, ok := strings.CutPrefix(sameHost(link), f.web+"/")
	i := strings.LastIndex(rest, f.path()) // a repo can be called "pull"
	if !ok || i < 1 {
		return "", "", fmt.Errorf("%q is no request on %s", link, f.web)
	}
	return rest[:i], rest[i+len(f.path()):], nil
}

// sameHost writes the host of an address the way forges do: small letters, no default port.
func sameHost(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return link
	}
	host := strings.ToLower(u.Host)
	if p := u.Port(); u.Scheme == "https" && p == "443" || u.Scheme == "http" && p == "80" {
		host = strings.TrimSuffix(host, ":"+p)
	}
	return strings.Replace(link, u.Host, host, 1)
}

type client struct {
	web, api, auth, gitUser string
	token, ca               string
	approver                string // the token of the second account
	http                    *http.Client
}

func newClient(token, caFile string) (*client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialTLSContext = nil // a tracker may have set it, and its authority is not for this connection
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
	return &client{token: token, ca: caFile, http: &http.Client{Transport: t, Timeout: 2 * time.Minute,
		// A redirect would turn a POST into a GET, or send the request to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *client) Remote(repo string) (string, []string, []string) {
	basic := c.basic()
	env := []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http." + c.web + "/.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false"}
	if c.ca != "" {
		env = append(env, "GIT_SSL_CAINFO="+c.ca)
	}
	secrets := []string{c.token, basic}
	if c.approver != "" {
		secrets = append(secrets, c.approver)
	}
	return c.web + "/" + repo + ".git", env, secrets
}

type httpError struct {
	code int
	text string
	busy bool // it answers later
}

func (e *httpError) Error() string { return e.text }

// atOnce in a context makes every call end at once when the server is busy.
type atOnce struct{}

// do sends one call. Reads are tried again when the server is busy; writes never are, because the
// first one may have worked.
func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	b, err := c.raw(ctx, method, path, in)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: the answer is not the expected JSON: %w", method, path, err)
	}
	return nil
}

func (c *client) raw(ctx context.Context, method, path string, in any) ([]byte, error) {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return nil, err
		}
	}
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, method, c.api+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", c.auth)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode/100 == 2 {
			return b, nil
		}
		busy, delay := ports.Busy(resp, b, try)
		if busy && method == http.MethodGet && try < 3 && ctx.Value(atOnce{}) == nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
				continue
			}
		}
		text := fmt.Sprintf("%s %s: %s %s", method, path, resp.Status, message([]byte(c.clean(string(b)))))
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%s: %w", text, ports.ErrNotFound)
		}
		return nil, &httpError{resp.StatusCode, text, busy}
	}
}

// message is what the forge says about an error, as one short line.
func (c *client) basic() string {
	return base64.StdEncoding.EncodeToString([]byte(c.gitUser + ":" + c.token))
}

// clean removes the credential from a text of the forge. Do it before the text is cut, because half
// a token is still a secret.
func (c *client) clean(s string) string {
	if c.approver != "" {
		s = strings.ReplaceAll(s, c.approver, "[token]")
	}
	return strings.NewReplacer(c.token, "[token]", c.basic(), "[token]").Replace(s)
}

func message(b []byte) string {
	var m struct {
		Message, Error any
		Errors         []struct{ Message, Field, Code string } // GitHub: the reasons of a 422
	}
	if json.Unmarshal(b, &m) != nil { // another forge may use one of the names for something else
		m.Errors = nil
	}
	if m.Message == nil {
		m.Message = m.Error
	}
	if m.Message == nil {
		return ""
	}
	text := fmt.Sprint(m.Message)
	for _, e := range m.Errors {
		text += "; " + cmp.Or(e.Message, e.Field+" "+e.Code)
	}
	return strings.Join(strings.Fields(tail(text, 300)), " ")
}

func tail(s string, n int) string {
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return strings.ToValidUTF8(s, "")
}

// pages reads a whole list. Each forge caps the page size, so an empty page is the only safe end.
func pages[T any](ctx context.Context, c *client, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= 100; page++ {
		var part []T
		if err := c.do(ctx, "GET", fmt.Sprintf("%s%sper_page=100&limit=50&page=%d", path, sep, page), nil, &part); err != nil {
			return nil, err
		}
		if len(part) == 0 {
			return all, nil
		}
		all = append(all, part...)
	}
	return nil, fmt.Errorf("GET %s: more than 100 pages", path)
}
