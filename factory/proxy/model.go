package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Upstream is the model server of one role. Only this process knows the key.
type Upstream struct {
	Provider string  `json:"provider"` // anthropic, openai, openai-compatible, bedrock, vertex
	URL      string  `json:"url"`
	Model    string  `json:"model"`
	Key      string  `json:"key,omitempty"`
	Price    Price   `json:"price"`
	LimitUSD float64 `json:"limit_usd"` // 0: nothing may be spent, so only a model without a price works
}

// Event is one line from the proxy to the router.
type Event struct {
	Type         string  `json:"type"` // ready, usage, limit, refused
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
	now    func() time.Time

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
		return nil, fmt.Errorf("model server %s needs a url", up.Provider)
	}
	m := &Model{up: up, base: base, report: report, now: time.Now, client: &http.Client{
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
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEvent))
	if err != nil {
		m.deny(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	body, asked, err := m.prepare(raw)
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
	if !m.reserve(asked) {
		m.report(Event{Type: "limit", Text: fmt.Sprintf("the job would pass its limit of %.2f USD", m.up.LimitUSD)})
		m.deny(w, http.StatusForbidden, "the job reached its spending limit")
		return
	}

	// The worker may hang up, but what the model server does is still paid for, so the call goes on.
	resp, err := m.call(context.WithoutCancel(r.Context()), path, r.Header, body)
	if err != nil {
		m.settle(asked, 0)
		m.deny(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		m.settle(asked, 0)
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if c := resp.StatusCode; c == 401 || c == 403 || c/100 == 3 || len(m.up.Key) > 0 && bytes.Contains(text, []byte(m.up.Key)) {
			m.report(Event{Type: "refused", Text: fmt.Sprintf("the model server answered with status %d", c)})
			m.deny(w, http.StatusBadGateway, fmt.Sprintf("the model server answered with status %d", c)) // its text may repeat the key
			return
		}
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
	for gone := false; ; {
		n, err := in.Read(buf)
		if n > 0 && !gone {
			_, werr := w.Write(buf[:n])
			gone = werr != nil || flush.Flush() != nil
		}
		if err != nil {
			break
		}
	}
	tokens, found := count.done()
	if free {
		m.settle(asked, 0)
		return
	}
	usd := m.up.Price.cost(tokens)
	if !found {
		usd = asked // nobody knows what it cost, so the highest possible price counts
	}
	m.settle(asked, usd)
	m.report(Event{Type: "usage", InputTokens: tokens.Input + tokens.CacheRead + tokens.CacheWrite + tokens.CacheWriteLong, OutputTokens: tokens.Output, USD: usd, Measured: found})
}

func copyHeader(w http.ResponseWriter, resp *http.Response) {
	for _, k := range []string{"Content-Type", "Cache-Control", "Retry-After", "Request-Id", "X-Request-Id", "X-Amzn-Requestid", "X-Amzn-Bedrock-Content-Type"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
}

// call sends the body with the router's credential. Nothing but a few harmless headers of the worker passes.
func (m *Model) call(ctx context.Context, path string, from http.Header, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", m.base.String()+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("the model server has no valid address")
	}
	for _, k := range []string{"Accept", "Content-Type", "Anthropic-Version", "Anthropic-Beta", "X-Amzn-Bedrock-Accept"} {
		if v := from.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if beta := req.Header.Get("Anthropic-Beta"); beta != "" {
		req.Header.Set("Anthropic-Beta", dearBeta.ReplaceAllString(beta, ""))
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
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, errors.New("the model server does not answer") // the error text holds the address
	}
	return resp, nil
}

// dearBeta matches switches that raise the price above the one that the proxy counts with.
var dearBeta = regexp.MustCompile(`(context-1m|fast-mode)-[0-9-]+,?`)

func (m *Model) reserve(usd float64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if usd > 0 && m.spent+m.reserved+usd > m.up.LimitUSD {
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

const defaultOutput = 32_000 // tokens that count when a request sets no limit of its own

// prepare rewrites the request and returns the most that it can cost.
func (m *Model) prepare(raw []byte) (body []byte, usd float64, err error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v map[string]any
	if d.Decode(&v) != nil || v == nil {
		return nil, 0, errors.New("the request is not a JSON object")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, 0, errors.New("the request is not one JSON object")
	}
	if what := leavesSandbox(v); what != "" {
		return nil, 0, errors.New("the model server may not open " + what + " for a worker")
	}
	for _, k := range []string{"service_tier", "speed", "inference_geo", "performanceConfig", "serviceTier", "n"} { // they change the price
		delete(v, k)
	}
	switch m.up.Provider {
	case "anthropic":
		v["model"] = m.up.Model
	case "openai", "openai-compatible":
		v["model"] = m.up.Model
		if s, _ := v["stream"].(bool); s && v["messages"] != nil {
			v["stream_options"] = map[string]any{"include_usage": true}
		}
	case "vertex", "bedrock":
		delete(v, "model") // the path names it
		if m.up.Provider == "vertex" && v["anthropic_version"] == nil {
			v["anthropic_version"] = "vertex-2023-10-16"
		}
	}
	out := int64(defaultOutput)
	limits := []any{v["max_tokens"], v["max_completion_tokens"], v["max_output_tokens"]}
	if c, ok := v["inferenceConfig"].(map[string]any); ok {
		limits = append(limits, c["maxTokens"])
	}
	for _, l := range limits {
		if n, ok := l.(json.Number); ok {
			if i, err := n.Int64(); err == nil && i > 0 {
				out = i
				break
			}
		}
	}
	if body, err = json.Marshal(v); err != nil {
		return nil, 0, err
	}
	dearest := max(m.up.Price.Input, m.up.Price.CacheWrite)
	if m.up.Price.CacheWrite > 0 {
		dearest = max(dearest, 2*m.up.Price.Input)
	}
	// A token has at least two bytes on average, in code as well as in text.
	return body, (float64(len(body))/2*dearest + float64(out)*m.up.Price.Output) / 1e6, nil
}

// clientTools are tool types that the harness runs itself, inside the sandbox.
var clientTools = regexp.MustCompile(`^(function|custom|local_shell|shell|apply_patch|tool_search|namespace|(bash|text_editor|computer|memory)_\d+)$`)

// leavesSandbox finds features that make the model server open an address or run code. With them a
// worker could reach hosts that the allow list closes.
func leavesSandbox(v map[string]any) string {
	for _, k := range []string{"mcp_servers", "container", "background", "web_search_options", "prompt", "conversation"} {
		if x, ok := v[k]; ok && x != nil && x != false {
			return k
		}
	}
	if tools, ok := v["tools"].([]any); ok {
		for _, t := range tools {
			t, _ := t.(map[string]any)
			if kind, ok := t["type"].(string); ok && !clientTools.MatchString(kind) {
				return "the tool " + kind
			}
		}
	}
	for _, k := range []string{"messages", "input", "system"} {
		if linked(v[k]) {
			return "a linked file"
		}
	}
	return ""
}

// linked finds content that names an address instead of holding the data.
func linked(v any) bool {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			if linked(x) {
				return true
			}
		}
	case map[string]any:
		kind, _ := v["type"].(string)
		remote := func(x any) bool {
			if o, ok := x.(map[string]any); ok {
				x = o["url"]
			}
			s, ok := x.(string)
			return ok && !strings.HasPrefix(s, "data:")
		}
		switch kind {
		case "url", "file":
			if remote(v["url"]) || v["file_id"] != nil {
				return true
			}
		case "image_url", "input_image", "input_file":
			if remote(v["image_url"]) || remote(v["file_url"]) || v["file_id"] != nil {
				return true
			}
		}
		if v["s3Location"] != nil {
			return true
		}
		for k, x := range v {
			if kind == "tool_use" && k == "input" { // arguments of an earlier tool call are only text
				continue
			}
			if linked(x) {
				return true
			}
		}
	}
	return false
}
