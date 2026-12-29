package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// Upstream is the model server of one role. Only this process knows the key.
type Upstream struct {
	Provider string          `json:"provider"` // anthropic, openai, openai-compatible, bedrock, vertex
	URL      string          `json:"url"`
	Model    string          `json:"model"`
	Key      string          `json:"key,omitempty"`
	Price    Price           `json:"price"`
	LimitUSD contract.Amount `json:"limit_usd"` // 0: nothing may be spent, so only a model without a price works
}

// Event is one line from the proxy to the router.
type Event struct {
	Type         string  `json:"type"` // ready, ask, usage, limit, refused, end
	InputTokens  int64   `json:"input_tokens,omitempty"`
	OutputTokens int64   `json:"output_tokens,omitempty"`
	USD          float64 `json:"usd,omitempty"`
	Measured     bool    `json:"measured,omitempty"`
	Text         string  `json:"text,omitempty"`
}

// Model is the worker's only way to a model. It sets the model, adds the credential, counts what
// the answer cost and refuses work that could pass the limit.
type Model struct {
	up     Upstream
	base   *url.URL
	region string
	google *google
	client *http.Client
	report func(Event)
	may    func() bool // asks the router before a call that costs money; nil: nobody to ask
	now    func() time.Time

	patience time.Duration // how long a free call goes on without its worker

	slots   chan struct{} // open calls
	reading sync.Mutex    // one body at a time is taken apart, because that needs much memory

	mu       sync.Mutex
	spent    float64
	reserved float64
}

var awsRegion = regexp.MustCompile(`bedrock-runtime(?:-fips)?\.([a-z0-9-]+)\.`)

func NewModel(up Upstream, report func(Event)) (*Model, error) {
	defaults := map[string]string{"anthropic": "https://api.anthropic.com", "openai": "https://api.openai.com/v1"}
	if up.URL == "" {
		up.URL = defaults[up.Provider]
	}
	base, err := url.Parse(strings.TrimSuffix(up.URL, "/"))
	if err != nil || base.Host == "" || base.Scheme != "http" && base.Scheme != "https" || base.User != nil {
		return nil, fmt.Errorf("model server %s needs a url such as https://models.example.com/v1, without a name or a password in it", up.Provider)
	}
	m := &Model{up: up, base: base, report: report, now: time.Now, patience: 30 * time.Second, slots: make(chan struct{}, 8), client: &http.Client{
		Timeout:       30 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // the key stays with the configured host
	}}
	switch up.Provider {
	case "anthropic", "openai":
		if up.Key == "" {
			return nil, fmt.Errorf("model server %s needs a key", up.Provider)
		}
	case "openai-compatible":
	case "bedrock":
		if up.Key == "" {
			return nil, errors.New("model server bedrock needs a key")
		}
		found := awsRegion.FindStringSubmatch(base.Host + ".")
		if found == nil {
			return nil, errors.New("the bedrock url must look like https://bedrock-runtime.<region>.amazonaws.com")
		}
		m.region = found[1]
	case "vertex":
		if up.Key == "" || !strings.Contains(base.Path, "/projects/") || !strings.Contains(base.Path, "/locations/") {
			return nil, errors.New("vertex needs a key and a url that ends with /v1/projects/<project>/locations/<region>")
		}
		m.google = &google{key: up.Key, client: m.client}
	default:
		return nil, fmt.Errorf("no model server %q", up.Provider)
	}
	return m, nil
}

// target maps the worker's path to the path of the model server. Everything else stays closed, so
// the credential cannot be used for files, batches or administration.
func (m *Model) target(path string) (string, bool) {
	verb := path[strings.LastIndexAny(path, "/:")+1:]
	switch m.up.Provider {
	case "anthropic":
		return path, path == "/v1/messages" || path == "/v1/messages/count_tokens"
	case "openai", "openai-compatible":
		p := strings.TrimPrefix(path, "/v1")
		return p, p == "/chat/completions" || p == "/responses"
	case "bedrock":
		ok := strings.HasPrefix(path, "/model/") && (verb == "invoke" || verb == "invoke-with-response-stream" || verb == "converse" || verb == "converse-stream")
		return "/model/" + awsEscape(m.up.Model, false) + "/" + verb, ok
	case "vertex":
		ok := strings.Contains(path, "/publishers/anthropic/models/") && (verb == "rawPredict" || verb == "streamRawPredict")
		return "/publishers/anthropic/models/" + m.up.Model + ":" + verb, ok
	}
	return "", false
}

// vertex returns the path for a request in the plain Anthropic form.
func (m *Model) vertex(body []byte) string {
	var v struct{ Stream bool }
	json.Unmarshal(body, &v)
	verb := map[bool]string{true: "streamRawPredict", false: "rawPredict"}[v.Stream]
	return "/publishers/anthropic/models/" + m.up.Model + ":" + verb
}

// deny answers in the error form that the harnesses show to a person.
func (m *Model) deny(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "proofmill", "message": "proofmill: " + text}})
}

const maxBody = 8 << 20

// read takes one request. The memory of this container is small, so size and number are limited.
func (m *Model) read(w http.ResponseWriter, r *http.Request, path string, plain bool) (body []byte, usd float64, code int, err error) {
	m.reading.Lock()
	defer m.reading.Unlock()
	c := http.NewResponseController(w)
	c.SetReadDeadline(time.Now().Add(time.Minute))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return nil, 0, http.StatusRequestEntityTooLarge, err
	}
	c.SetReadDeadline(time.Time{})
	if plain {
		path = m.vertex(raw)
	}
	body, usd, err = m.prepare(raw, path)
	return body, usd, http.StatusForbidden, err
}

func (m *Model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && (r.URL.Path == "/v1/models" || r.URL.Path == "/models") {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []map[string]string{{"id": m.up.Model, "object": "model", "owned_by": "proofmill"}}})
		return
	}
	path, ok := m.target(r.URL.Path)
	plain := m.up.Provider == "vertex" && r.URL.Path == "/v1/messages" // a harness that knows nothing of Vertex
	ok = ok || plain
	if r.Method != "POST" || !ok {
		m.deny(w, http.StatusForbidden, "this call is not open to workers")
		return
	}
	m.slots <- struct{}{}
	defer func() { <-m.slots }()
	body, asked, code, err := m.read(w, r, path, plain)
	if code == http.StatusRequestEntityTooLarge {
		m.deny(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	if err != nil {
		m.report(Event{Type: "refused", Text: err.Error()})
		m.deny(w, http.StatusForbidden, err.Error())
		return
	}
	if plain {
		path = m.vertex(body)
	}
	free := strings.HasSuffix(path, "/count_tokens")
	if free {
		asked = 0
	}
	if asked > 0 && m.may != nil && !m.may() {
		m.deny(w, http.StatusForbidden, "the job is over")
		return
	}
	if !m.reserve(asked) {
		m.report(Event{Type: "limit", Text: fmt.Sprintf("the job would pass its limit of %.2f USD", m.up.LimitUSD)})
		m.deny(w, http.StatusForbidden, "the job reached its spending limit")
		return
	}

	// The worker may hang up, but what the model server does is still paid for, so the call goes on. A
	// call that costs nothing ends soon after the worker: a model of one's own may answer one at a time.
	// Not at once, because a client that only closed its sending side looks the same and still listens.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	if asked == 0 {
		defer context.AfterFunc(r.Context(), func() { time.AfterFunc(m.patience, cancel) })()
	}
	resp, sent, err := m.call(ctx, path, r.Header, body)
	if err != nil {
		if ctx.Err() == nil {
			m.report(Event{Type: "refused", Text: err.Error()})
		}
		if sent && asked > 0 { // the server may have done the work
			m.settle(asked, asked)
			m.report(Event{Type: "usage", USD: asked})
		} else {
			m.settle(asked, 0)
		}
		m.deny(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		m.settle(asked, 0)
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if c := resp.StatusCode; c == 401 || c == 403 || c/100 == 3 || m.secret(text, resp.Request.Header) {
			m.report(Event{Type: "refused", Text: fmt.Sprintf("the model server answered with status %d", c)})
			m.deny(w, http.StatusBadGateway, fmt.Sprintf("the model server answered with status %d", c))
			return
		}
		m.report(Event{Type: "refused", Text: fmt.Sprintf("the model server answered with status %d%s", resp.StatusCode, reason(text))})
		copyHeader(w, resp)
		w.WriteHeader(resp.StatusCode)
		w.Write(text)
		return
	}

	count := &meter{kind: strings.ToLower(resp.Header.Get("Content-Type"))}
	copyHeader(w, resp)
	w.WriteHeader(resp.StatusCode)
	flush := http.NewResponseController(w)
	in := io.TeeReader(resp.Body, count)
	buf := make([]byte, 32<<10)
	complete := false
	for gone := false; ; {
		n, err := in.Read(buf)
		if n > 0 && !gone {
			_, werr := w.Write(buf[:n])
			gone = werr != nil || flush.Flush() != nil
		}
		if err != nil {
			complete = err == io.EOF
			break
		}
	}
	defer func() {
		if !complete { // the harness must not take half an answer for a whole one
			panic(http.ErrAbortHandler)
		}
	}()
	tokens, found := count.done()
	if free {
		m.settle(asked, 0)
		return
	}
	usd := m.up.Price.cost(tokens)
	if found = found && complete; !found {
		usd = max(usd, asked) // nobody knows what it cost, so the highest possible price counts
	}
	m.settle(asked, usd)
	m.report(Event{Type: "usage", InputTokens: tokens.Input + tokens.CacheRead + tokens.CacheWrite + tokens.CacheWriteLong, OutputTokens: tokens.Output, USD: usd, Measured: found})
}

// reason returns the message in the error of a model server, for example that the text is too long.
func reason(text []byte) string {
	var e struct{ Error struct{ Message string } }
	if json.Unmarshal(text, &e) != nil || e.Error.Message == "" {
		return ""
	}
	s := e.Error.Message
	return ": " + strings.ToValidUTF8(s[:min(len(s), 200)], "")
}

// secret reports whether a text repeats a credential of the request.
func (m *Model) secret(text []byte, sent http.Header) bool {
	words := append(strings.Split(m.up.Key, ":"), m.up.Key, strings.TrimPrefix(sent.Get("Authorization"), "Bearer "), sent.Get("X-Amz-Security-Token"))
	return slices.ContainsFunc(words, func(s string) bool { return len(s) >= 8 && bytes.Contains(text, []byte(s)) })
}

func copyHeader(w http.ResponseWriter, resp *http.Response) {
	for _, k := range []string{"Content-Type", "Cache-Control", "Retry-After", "Request-Id", "X-Request-Id", "X-Amzn-Requestid", "X-Amzn-Bedrock-Content-Type"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
}

// call sends the body with the router's credential, and says whether the model server may have got it. Nothing but a few harmless headers of the worker passes.
func (m *Model) call(ctx context.Context, path string, from http.Header, body []byte) (resp *http.Response, sent bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "POST", m.base.String()+path, bytes.NewReader(body))
	if err != nil {
		return nil, false, errors.New("the model server has no valid address")
	}
	for _, k := range []string{"Accept", "Content-Type", "Anthropic-Version", "X-Amzn-Bedrock-Accept"} {
		if v := from.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if m.up.Provider == "anthropic" || m.up.Provider == "vertex" {
		if b := betas(strings.Split(strings.Join(from.Values("Anthropic-Beta"), ","), ",")); len(b) > 0 {
			req.Header.Set("Anthropic-Beta", strings.Join(b, ","))
		}
	}
	switch m.up.Provider {
	case "anthropic":
		req.Header.Set("X-Api-Key", m.up.Key)
		if req.Header.Get("Anthropic-Version") == "" {
			req.Header.Set("Anthropic-Version", "2023-06-01")
		}
	case "openai", "openai-compatible":
		if m.up.Key != "" {
			req.Header.Set("Authorization", "Bearer "+m.up.Key)
		}
	case "bedrock":
		if part := strings.Split(m.up.Key, ":"); len(part) == 2 || len(part) == 3 { // access key : secret key [: session]
			signAWS(req, body, part[0], part[1], strings.Join(part[2:], ""), m.region, "bedrock", m.now())
		} else {
			req.Header.Set("Authorization", "Bearer "+m.up.Key)
		}
	case "vertex":
		token, err := m.google.access(ctx, m.now())
		if err != nil {
			return nil, false, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent = true }}))
	if resp, err = m.client.Do(req); err != nil {
		return nil, sent, errors.New("the model server does not answer") // the error text holds the address
	}
	return resp, true, nil
}

func (m *Model) reserve(usd float64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if usd > 0 && m.spent+m.reserved+usd > float64(m.up.LimitUSD) {
		return false
	}
	m.reserved += usd
	return true
}

func (m *Model) settle(reserved, usd float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reserved -= reserved
	m.spent += usd
}

// close counts the calls that did not end in time with their highest price.
func (m *Model) close() {
	m.mu.Lock()
	open := m.reserved
	m.mu.Unlock()
	if open > 1e-12 {
		m.report(Event{Type: "usage", USD: open})
	}
}
