package proxy

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

const fakeKey = "sk-" + "FAKE-never-a-real-key-0123456789"

// The published test suite of AWS Signature Version 4 uses these values.
func TestSignAWS(t *testing.T) {
	now, _ := time.Parse("20060102T150405Z", "20150830T123600Z")
	for _, c := range []struct{ method, url, want string }{
		{"GET", "https://example.amazonaws.com/", "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		{"POST", "https://example.amazonaws.com/", "5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b"},
		{"GET", "https://example.amazonaws.com/?Param2=value2&Param1=value1", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
	} {
		r, _ := http.NewRequest(c.method, c.url, nil)
		signAWS(r, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "", "us-east-1", "service", now)
		if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.want) {
			t.Errorf("%s %s: %s", c.method, c.url, got)
		}
	}
}

func frame(payload string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(16+len(payload)))
	b = append(b, 0, 0, 0, 0, 0, 0, 0, 0) // no headers; the checksums are not looked at
	return append(append(b, payload...), 0, 0, 0, 0)
}

type seen struct {
	path string
	head http.Header
	body map[string]any
}

// serve starts a model server that answers with body, and the proxy in front of it.
func serve(t *testing.T, up Upstream, kind, body string) (proxy string, got *seen, events func() []Event) {
	t.Helper()
	got = &seen{}
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got.path, got.head, got.body = r.URL.EscapedPath(), r.Header.Clone(), nil
		json.NewDecoder(r.Body).Decode(&got.body)
		mu.Unlock()
		w.Header().Set("Content-Type", kind)
		io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	up.URL = server.URL + up.URL
	if up.LimitUSD == 0 {
		up.LimitUSD = 100
	}
	var list []Event
	report := func(e Event) { mu.Lock(); list = append(list, e); mu.Unlock() }
	var m *Model
	var err error
	if up.Provider == "bedrock" { // the region comes from the host name
		m, err = NewModel(Upstream{Provider: up.Provider, URL: "https://bedrock-runtime.eu-west-1.amazonaws.com", Model: up.Model, Key: up.Key, Price: up.Price, LimitUSD: up.LimitUSD}, report)
		if err == nil {
			m.base, _ = url.Parse(server.URL)
		}
	} else {
		m, err = NewModel(up, report)
	}
	if err != nil {
		t.Fatal(err)
	}
	p := httptest.NewServer(m)
	t.Cleanup(p.Close)
	return p.URL, got, func() []Event { mu.Lock(); defer mu.Unlock(); return list }
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("X-Api-Key", "from-the-worker")
	req.Header.Set("Authorization", "Bearer from-the-worker")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestEveryProvider(t *testing.T) {
	price := Price{Input: 1, Output: 10, CacheRead: 0.1, CacheWrite: 1.25}
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(rsaKey)
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.FormValue("assertion"), ".") != 2 {
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, `{"access_token":"short-lived","expires_in":3600}`)
	}))
	defer tokens.Close()
	account, _ := json.Marshal(serviceAccount{Email: "f@example.com", Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), TokenURL: tokens.URL})
	anthropicStream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50}}\n\n"
	wrapped := func(s string) string { return `{"bytes":"` + base64.StdEncoding.EncodeToString([]byte(s)) + `"}` }
	for name, c := range map[string]struct {
		up               Upstream
		path, kind, body string
		wantPath, auth   string
		in, out          int64
		usd              float64
	}{
		"anthropic": {Upstream{Provider: "anthropic", Key: fakeKey}, "/v1/messages", "text/event-stream", anthropicStream,
			"/v1/messages", "", 1100, 50, (100 + 1000*0.1 + 500) / 1e6},
		"openai chat": {Upstream{Provider: "openai", Key: fakeKey, URL: "/v1"}, "/v1/chat/completions", "text/event-stream",
			"data: {\"choices\":[],\"usage\":null}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":50,\"prompt_tokens_details\":{\"cached_tokens\":40}}}\n\ndata: [DONE]\n\n",
			"/v1/chat/completions", "Bearer " + fakeKey, 100, 50, (60 + 4 + 500) / 1e6},
		"openai responses": {Upstream{Provider: "openai-compatible", URL: "/v1"}, "/v1/responses", "text/event-stream",
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":50,\"input_tokens_details\":{\"cached_tokens\":40}}}}\n\n",
			"/v1/responses", "", 100, 50, (60 + 4 + 500) / 1e6},
		"bedrock invoke": {Upstream{Provider: "bedrock", Key: "AKIDEXAMPLE:fake/secret"}, "/model/other/invoke-with-response-stream", "application/vnd.amazon.eventstream",
			string(frame(wrapped(`{"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":1}}}`))) + string(frame(wrapped(`{"type":"message_delta","usage":{"output_tokens":50}}`))),
			"/model/the%3Amodel/invoke-with-response-stream", "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/", 100, 50, 600.0 / 1e6},
		"bedrock converse": {Upstream{Provider: "bedrock", Key: "plain-bedrock-key"}, "/model/x/converse-stream", "application/vnd.amazon.eventstream",
			string(frame(`{"usage":{"inputTokens":100,"outputTokens":50,"totalTokens":150}}`)),
			"/model/the%3Amodel/converse-stream", "Bearer plain-bedrock-key", 100, 50, 600.0 / 1e6},
		"vertex": {Upstream{Provider: "vertex", Key: string(account), URL: "/v1/projects/p/locations/eu"}, "/v1/projects/evil/locations/x/publishers/anthropic/models/m:streamRawPredict", "text/event-stream", anthropicStream,
			"/v1/projects/p/locations/eu/publishers/anthropic/models/the:model:streamRawPredict", "Bearer short-lived", 1100, 50, (100 + 1000*0.1 + 500) / 1e6},
		"vertex, plain form": {Upstream{Provider: "vertex", Key: "plain-access-token", URL: "/v1/projects/p/locations/eu"}, "/v1/messages", "text/event-stream", anthropicStream,
			"/v1/projects/p/locations/eu/publishers/anthropic/models/the:model:streamRawPredict", "Bearer plain-access-token", 1100, 50, (100 + 1000*0.1 + 500) / 1e6},
	} {
		t.Run(name, func(t *testing.T) {
			c.up.Model, c.up.Price = "the:model", price
			proxy, got, events := serve(t, c.up, c.kind, c.body)
			code, body := post(t, proxy+c.path, `{"model":"dearest-model","stream":true,"max_tokens":100,"messages":[]}`)
			if code != 200 || body != c.body {
				t.Fatalf("%d %q", code, body)
			}
			if got.path != c.wantPath {
				t.Errorf("path %s", got.path)
			}
			if auth := got.head.Get("Authorization"); !strings.HasPrefix(auth, c.auth) || strings.Contains(auth, "from-the-worker") || c.auth == "" && auth != "" {
				t.Errorf("Authorization: %q", auth)
			}
			if want := map[bool]string{true: fakeKey}[c.up.Provider == "anthropic"]; got.head.Get("X-Api-Key") != want {
				t.Errorf("X-Api-Key: %q", got.head.Get("X-Api-Key"))
			}
			if model, ok := got.body["model"]; ok && model != "the:model" {
				t.Errorf("the worker chose model %v", model)
			}
			ev := events()
			if len(ev) != 1 || ev[0].InputTokens != c.in || ev[0].OutputTokens != c.out || !ev[0].Measured || ev[0].USD < c.usd*0.999 || ev[0].USD > c.usd*1.001 {
				t.Errorf("events %+v, want %d %d %v", ev, c.in, c.out, c.usd)
			}
		})
	}
}

func TestLimit(t *testing.T) {
	up := Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", Price: Price{Input: 1, Output: 10}, LimitUSD: 0.01}
	// Each call costs 0.005: the third one would pass 0.01, however many arrive at the same time.
	proxy, _, events := serve(t, up, "application/json", `{"usage":{"input_tokens":0,"output_tokens":500}}`)
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			resp, err := http.Post(proxy+"/v1/messages", "", strings.NewReader(`{"max_tokens":450,"messages":[]}`))
			if err == nil {
				resp.Body.Close()
			}
		})
	}
	wg.Wait()
	usd, stopped := 0.0, false
	for _, e := range events() {
		usd += e.USD
		stopped = stopped || e.Type == "limit"
	}
	if usd > 0.0101 || usd < 0.004 || !stopped {
		t.Errorf("spent %v, stopped %v", usd, stopped)
	}
	// An answer without a figure counts with its highest price.
	proxy, _, events = serve(t, up, "application/json", `{}`)
	post(t, proxy+"/v1/messages", `{"max_tokens":700,"messages":[]}`)
	if e := events(); len(e) != 1 || e[0].Measured || e[0].USD < 0.007 {
		t.Errorf("%+v", e)
	}
	if code, _ := post(t, proxy+"/v1/messages", `{"max_tokens":700,"messages":[]}`); code != 403 {
		t.Error("work went on after the limit")
	}
}

func TestRefused(t *testing.T) {
	proxy, got, _ := serve(t, Upstream{Provider: "anthropic", Key: fakeKey, Model: "m"}, "application/json", `{"usage":{"input_tokens":1,"output_tokens":1}}`)
	for name, c := range map[string]struct{ path, body string }{
		"files":         {"/v1/files", `{}`},
		"admin":         {"/v1/organizations/api_keys", `{}`},
		"dots":          {"/v1/messages/../files", `{}`},
		"web fetch":     {"/v1/messages", `{"tools":[{"type":"web_fetch_20250910","name":"web_fetch"}]}`},
		"code":          {"/v1/messages", `{"tools":[{"type":"code_execution_20250825","name":"c"}]}`},
		"mcp":           {"/v1/messages", `{"mcp_servers":[{"type":"url","url":"https://x.test"}]}`},
		"linked image":  {"/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.test/?secret"}}]}]}`},
		"linked result": {"/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"url","url":"http://x"}}]}]}]}`},
		"openai image":  {"/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x.test"}}]}]}`},
		"not json":      {"/v1/messages", `{} {}`},
	} {
		got.path = ""
		if code, _ := post(t, proxy+c.path, c.body); code != 403 || got.path != "" {
			t.Errorf("%s: %d, the model server saw %q", name, code, got.path)
		}
	}
	// Control: ordinary tools, an earlier tool call with an address, and an embedded image pass.
	code, body := post(t, proxy+"/v1/messages", `{"tools":[{"name":"x","input_schema":{}},{"type":"bash_20250124","name":"bash"}],"messages":[{"role":"assistant","content":[
		{"type":"tool_use","id":"1","name":"fetch","input":{"type":"url","url":"https://x.test"}}]},{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"eA=="}}]}]}`)
	if code != 200 {
		t.Error(code, body)
	}
}

func TestKeyStaysInside(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"error text": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			io.WriteString(w, "bad key "+r.Header.Get("X-Api-Key"))
		},
		"echo in 400": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			io.WriteString(w, r.Header.Get("X-Api-Key"))
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", 307) },
		"header": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Echo", r.Header.Get("X-Api-Key"))
			io.WriteString(w, `{}`)
		},
	} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; h(w, r) }))
		m, err := NewModel(Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`)))
		var head bytes.Buffer
		w.Header().Write(&head)
		if strings.Contains(head.String()+w.Body.String(), fakeKey) || calls != 1 {
			t.Errorf("%s: %d calls, %s %s", name, calls, head.String(), w.Body)
		}
		server.Close()
	}
}

func TestServeEndsWithTheRouter(t *testing.T) {
	in, router := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Serve(t.Context(), in, &out) }()
	io.WriteString(router, "{}\n")
	router.Close()
	select {
	case err := <-done:
		if err != nil || !strings.Contains(out.String(), "ready") {
			t.Error(err, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Error("the proxy outlives the router")
	}
}

// At the end an open call gets time, its cost is counted, and the last line says that nothing is missing.
func TestServeCountsOpenCalls(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":7}}`)
	}))
	defer server.Close()
	defer func() { listen = net.Listen }()
	asked, at := "", ""
	listen = func(network, addr string) (net.Listener, error) {
		l, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			asked, at = addr, l.Addr().String()
		}
		return l, err
	}
	c, _ := json.Marshal(Config{Listen: netip.MustParsePrefix("127.0.0.0/8"), Model: &Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL, Price: Price{Input: 1, Output: 1}, LimitUSD: 1}})
	in, router := io.Pipe()
	events, out := io.Pipe()
	go func() { Serve(t.Context(), in, out); out.Close() }()
	router.Write(append(c, '\n'))
	lines := bufio.NewScanner(events)
	next := func() (e Event) { lines.Scan(); json.Unmarshal(lines.Bytes(), &e); return e }
	if e := next(); e.Type != "ready" || asked != "127.0.0.1:"+ModelPort {
		t.Fatalf("%+v, listens on %q", e, asked)
	}
	go http.Post("http://"+at+"/v1/messages", "", strings.NewReader(`{"tools":[{"type":"`+strings.Repeat("x", 2<<20)+`"}]}`))
	if e := next(); e.Type != "refused" || len(e.Text) > 600 {
		t.Errorf("%s: a line of %d bytes", e.Type, len(e.Text))
	}
	go http.Post("http://"+at+"/v1/messages", "", strings.NewReader(`{"max_tokens":9}`))
	<-arrived
	router.Close()
	close(release)
	if e := next(); e.Type != "usage" || e.OutputTokens != 7 || !e.Measured {
		t.Errorf("%+v", e)
	}
	if e := next(); e.Type != "end" {
		t.Errorf("%+v", e)
	}
}

// The router books each call before it lets the next one go. Without its answer no call may start: the
// day can be used up, while the worker still runs.
func TestServeAsksBeforeEachCall(t *testing.T) {
	arrived := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":7}}`)
	}))
	defer server.Close()
	defer func() { listen = net.Listen }()
	at := ""
	listen = func(network, _ string) (net.Listener, error) {
		l, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			at = l.Addr().String()
		}
		return l, err
	}
	c, _ := json.Marshal(Config{Ask: true, Model: &Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL, Price: Price{Input: 1, Output: 1}, LimitUSD: 1}})
	in, router := io.Pipe()
	events, out := io.Pipe()
	go func() { Serve(t.Context(), in, out); out.Close() }()
	router.Write(append(c, '\n'))
	lines := bufio.NewScanner(events)
	want := func(kind string) {
		t.Helper()
		var e Event
		if lines.Scan(); json.Unmarshal(lines.Bytes(), &e) != nil || e.Type != kind {
			t.Fatalf("got %q, want %s", lines.Text(), kind)
		}
	}
	code := make(chan int, 1)
	call := func() {
		resp, err := http.Post("http://"+at+"/v1/messages", "", strings.NewReader(`{"max_tokens":9}`))
		if err != nil {
			code <- 0
			return
		}
		resp.Body.Close()
		code <- resp.StatusCode
	}
	want("ready")
	go call()
	want("ask")
	io.WriteString(router, "yes\n")
	want("usage")
	if got := <-code; got != 200 {
		t.Error("the first call got", got)
	}
	go call()
	want("ask")
	router.Close() // the job is over, and nobody answered
	want("end")
	if got := <-code; got != 403 || len(arrived) != 1 {
		t.Errorf("the second call got %d, and the model server saw %d calls", got, len(arrived))
	}
}

func TestConfigErrorHidesTheKey(t *testing.T) {
	err := Serve(t.Context(), strings.NewReader(`{"model":{"key":"`+fakeKey+"\"}\n"), io.Discard)
	if err == nil || strings.Contains(err.Error(), "FAKE") {
		t.Error(err)
	}
}

func TestBodySize(t *testing.T) {
	proxy, got, _ := serve(t, Upstream{Provider: "anthropic", Key: fakeKey, Model: "m"}, "application/json", `{"usage":{"input_tokens":1,"output_tokens":1}}`)
	if code, _ := post(t, proxy+"/v1/messages", `{"system":"`+strings.Repeat("x", maxBody)+`"}`); code != 413 || got.path != "" {
		t.Error(code, got.path)
	}
	if code, _ := post(t, proxy+"/v1/messages", `{"system":"`+strings.Repeat("x", maxBody/2)+`"}`); code != 200 {
		t.Error("control:", code)
	}
}

// The session token is part of what is signed.
func TestSignSession(t *testing.T) {
	r, _ := http.NewRequest("POST", "https://example.amazonaws.com/", nil)
	signAWS(r, nil, "AKIDEXAMPLE", "fake/secret", "fake-session", "us-east-1", "service", time.Now())
	if r.Header.Get("X-Amz-Security-Token") != "fake-session" || !strings.Contains(r.Header.Get("Authorization"), "x-amz-security-token") {
		t.Error(r.Header)
	}
}

func TestNoLimit(t *testing.T) {
	up := Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", Price: Price{Input: 1, Output: 10}, LimitUSD: contract.NoLimit}
	b, err := json.Marshal(up)
	if err != nil || !strings.Contains(string(b), `"limit_usd":"none"`) {
		t.Fatalf("%s %v", b, err)
	}
	var there Upstream // as the proxy reads it
	if err := json.Unmarshal(b, &there); err != nil {
		t.Fatal(err)
	}
	proxy, _, events := serve(t, there, "application/json", `{"usage":{"input_tokens":0,"output_tokens":500000000}}`)
	for range 2 {
		if code, body := post(t, proxy+"/v1/messages", `{"max_tokens":450,"messages":[]}`); code != 200 {
			t.Error(code, body)
		}
	}
	if e := events(); len(e) != 2 || e[1].USD < 4999 {
		t.Errorf("%+v", e)
	}
	for _, bad := range []string{`"all"`, `"inf"`, `[]`} {
		if json.Unmarshal([]byte(`{"limit_usd":`+bad+`}`), &there) == nil {
			t.Error("read as an amount:", bad)
		}
	}
}
