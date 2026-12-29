package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The highest number of output tokens stands in one field of the request, and the price of exactly
// that number is reserved.
func TestOutputLimit(t *testing.T) {
	const many = `128000`
	for name, c := range map[string]struct {
		provider, path, body, field string
		want                        int64 // 0: refused
	}{
		"none":          {"anthropic", "/v1/messages", `{}`, "max_tokens", defaultOutput},
		"given":         {"anthropic", "/v1/messages", `{"max_tokens":7}`, "max_tokens", 7},
		"wrong field":   {"anthropic", "/v1/messages", `{"max_tokens":7,"max_completion_tokens":` + many + `}`, "max_tokens", 7},
		"chat, both":    {"openai-compatible", "/chat/completions", `{"max_tokens":1,"max_completion_tokens":` + many + `}`, "max_completion_tokens", 128000},
		"chat, old":     {"openai", "/chat/completions", `{"max_tokens":7}`, "max_tokens", 7},
		"chat, none":    {"openai", "/chat/completions", `{}`, "max_completion_tokens", defaultOutput},
		"responses":     {"openai", "/responses", `{"max_tokens":1}`, "max_output_tokens", defaultOutput},
		"converse":      {"bedrock", "/model/m/converse", `{"max_tokens":1,"inferenceConfig":{"maxTokens":64000,"maxtokens":1}}`, "inferenceConfig", 64000},
		"converse more": {"bedrock", "/model/m/converse", `{"inferenceConfig":{"maxTokens":1},"additionalModelRequestFields":{"max_tokens":64000}}`, "inferenceConfig", 1},
		"fraction":      {"anthropic", "/v1/messages", `{"max_tokens":128000.0}`, "", 0},
		"exponent":      {"anthropic", "/v1/messages", `{"max_tokens":1e6}`, "", 0},
		"text":          {"anthropic", "/v1/messages", `{"max_tokens":"9"}`, "", 0},
		"negative":      {"anthropic", "/v1/messages", `{"max_tokens":-1}`, "", 0},
		"huge":          {"anthropic", "/v1/messages", `{"max_tokens":99999999999999999999}`, "", 0},
	} {
		m := &Model{up: Upstream{Provider: c.provider, Model: "m", Price: Price{Output: 1e6}}}
		body, usd, err := m.prepare([]byte(c.body), c.path)
		if (err == nil) != (c.want > 0) || usd != float64(c.want) {
			t.Errorf("%s: reserves %v, %v", name, usd, err)
			continue
		}
		var v map[string]any
		json.Unmarshal(body, &v)
		at := v
		if x, ok := v["inferenceConfig"].(map[string]any); ok {
			at, c.field = x, "maxTokens"
			if v["additionalModelRequestFields"] != nil && strings.Contains(string(body), "max_tokens") {
				t.Errorf("%s: %s", name, body)
			}
		}
		if n := strings.Count(strings.ToLower(string(body)), "max"); c.want > 0 && (at[c.field] != float64(c.want) || n != 1) {
			t.Errorf("%s: %s", name, body)
		}
	}
}

func TestOnlyKnownFieldsPass(t *testing.T) {
	for name, c := range map[string]struct{ provider, path, body string }{
		"fallbacks":    {"anthropic", "/v1/messages", `{"fallbacks":[{"model":"EVIL"}],"Model":"EVIL","service_tier":"EVIL","speed":"EVIL","context_management":{"edits":["EVIL"]}}`},
		"body betas":   {"vertex", "/x:rawPredict", `{"anthropic_beta":["context-1m-2025-08-07EVIL","fast-mode-EVIL"]}`},
		"other models": {"openai-compatible", "/chat/completions", `{"models":["EVIL"],"plugins":[{"id":"EVIL"}],"provider":{"order":["EVIL"]},"n":5,"prediction":"EVIL","modalities":["EVIL"]}`},
		"extra fields": {"bedrock", "/model/m/converse", `{"additionalModelRequestFields":{"mcp_servers":["EVIL"],"tools":["EVIL"]},"performanceConfig":{"latency":"EVIL"},"promptVariables":"EVIL"}`},
	} {
		m := &Model{up: Upstream{Provider: c.provider, Model: "m"}}
		body, _, err := m.prepare([]byte(c.body), c.path)
		if err != nil || strings.Contains(string(body), "EVIL") || strings.Contains(string(body), `"n"`) {
			t.Errorf("%s: %s %v", name, body, err)
		}
	}
	m := &Model{up: Upstream{Provider: "openai", Model: "m"}}
	body, _, err := m.prepare([]byte(`{"store":true,"input":"x","reasoning":{"effort":"low"}}`), "/responses")
	if err != nil || !strings.Contains(string(body), `"store":false`) || !strings.Contains(string(body), `"effort":"low"`) {
		t.Errorf("%s %v", body, err)
	}
	if got := strings.Join(betas([]string{"claude-code-20250219", " interleaved-thinking-2025-05-14", "context-context-1m-1-", "1m-2025-08-07", "fast-mode-2026-02-01"}), ","); got != "claude-code-20250219,interleaved-thinking-2025-05-14" {
		t.Error(got)
	}
}

// Everything that would make the model server open an address, run code or use what it stored.
func TestServerSideWorkIsRefused(t *testing.T) {
	const responses, chat, converse = "/responses", "/chat/completions", "/model/m/converse"
	for name, c := range map[string]struct {
		path, body string
		ok         bool
	}{
		"stored answer":        {responses, `{"previous_response_id":"r"}`, false},
		"stored item":          {responses, `{"input":[{"type":"item_reference","id":"x"}]}`, false},
		"hosted shell":         {responses, `{"tools":[{"type":"shell","environment":{"type":"container_auto"}}]}`, false},
		"shell without place":  {responses, `{"tools":[{"type":"shell"}]}`, false},
		"local shell":          {responses, `{"tools":[{"type":"shell","environment":{"type":"local"}}]}`, true},
		"nested search":        {responses, `{"tools":[{"type":"namespace","name":"n","tools":[{"type":"web_search"}]}]}`, false},
		"nested function":      {responses, `{"tools":[{"type":"namespace","name":"n","tools":[{"type":"function","name":"f"}]}]}`, true},
		"tools in the input":   {responses, `{"input":[{"type":"additional_tools","tools":[{"type":"web_search"}]}]}`, false},
		"screenshot link":      {responses, `{"input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","image_url":"https://x.test/s"}}]}`, false},
		"screenshot data":      {responses, `{"input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","image_url":"data:image/png;base64,eA=="}}]}`, true},
		"video link":           {chat, `{"messages":[{"content":[{"type":"video_url","video_url":{"url":"https://x.test"}}]}]}`, false},
		"other letters":        {chat, `{"messages":[{"content":[{"type":"image_url","Image_URL":"https://x.test"}]}]}`, false},
		"no type":              {chat, `{"tools":[{"googleSearch":{}}]}`, false},
		"two types":            {chat, `{"tools":[{"type":"function","Type":"web_search"}]}`, false},
		"system tool":          {converse, `{"toolConfig":{"tools":[{"systemTool":{"name":"nova_grounding"}}]}}`, false},
		"tool":                 {converse, `{"toolConfig":{"tools":[{"toolSpec":{"name":"x"}},{"cachePoint":{"type":"default"}}]}}`, true},
		"bucket":               {converse, `{"messages":[{"content":[{"video":{"source":{"s3Location":{"uri":"s3://x"}}}}]}]}`, false},
		"pdf":                  {converse, `{"messages":[{"content":[{"document":{"format":"pdf","source":{"bytes":"eA=="}}}]}]}`, false},
		"docx":                 {converse, `{"messages":[{"content":[{"document":{"format":"docx","source":{"bytes":"eA=="}}}]}]}`, false},
		"text as bytes":        {converse, `{"messages":[{"content":[{"document":{"format":"txt","source":{"bytes":"eA=="}}}]}]}`, false},
		"document as text":     {converse, `{"messages":[{"content":[{"document":{"format":"txt","source":{"text":"x"}}}]}]}`, true},
		"picture":              {converse, `{"messages":[{"content":[{"image":{"format":"png","source":{"bytes":"eA=="}}}]}]}`, true},
		"video":                {converse, `{"messages":[{"content":[{"video":{"format":"mp4","source":{"bytes":"eA=="}}}]}]}`, false},
		"audio":                {converse, `{"messages":[{"content":[{"audio":{"format":"mp3","source":{"bytes":"eA=="}}}]}]}`, false},
		"sound":                {chat, `{"messages":[{"content":[{"type":"input_audio","input_audio":{"data":"eA==","format":"wav"}}]}]}`, false},
		"beta as text":         {"/v1/messages", `{"anthropic_beta":"context-1m-2025-08-07"}`, false},
		"beta as object":       {"/v1/messages", `{"anthropic_beta":{"a":"b"}}`, false},
		"more fields as list":  {converse, `{"additionalModelRequestFields":[{"a":1}]}`, false},
		"tools as text":        {converse, `{"toolConfig":"x"}`, false},
		"address as tool text": {converse, `{"messages":[{"content":[{"toolUse":{"toolUseId":"1","name":"x","input":{"file_url":"https://x.test"}}}]}]}`, true},
		"address in text":      {chat, `{"messages":[{"role":"user","content":"see https://x.test"}]}`, true},
	} {
		m := &Model{up: Upstream{Provider: "openai", Model: "m"}}
		if _, _, err := m.prepare([]byte(c.body), c.path); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReserveCountsEveryByte(t *testing.T) {
	m := &Model{up: Upstream{Provider: "openai", Model: "m", Price: Price{Input: 1e6}}}
	for text, atLeast := range map[string]float64{strings.Repeat("7!", 5000): 10_000, strings.Repeat("ab", 5000): 5_000} {
		if _, usd, _ := m.prepare([]byte(`{"messages":[{"role":"user","content":"`+text+`"}]}`), "/chat/completions"); usd < atLeast || usd > atLeast+2_000 {
			t.Errorf("%s: %v tokens", text[:4], usd)
		}
	}
	if _, usd, _ := m.prepare([]byte(`{"messages":[{"content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,eA=="}}]}]}`), "/chat/completions"); usd < pictureTokens {
		t.Error("a small picture counts only", usd)
	}
}

// Whatever goes wrong on the way back, the cost is never counted too low.
func TestCostOfBrokenAnswers(t *testing.T) {
	price := Price{Input: 1, Output: 10, CacheWrite: 1.25}
	start := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"
	cut := func(text string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, text)
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}
	answer := func(kind, text string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind)
			io.WriteString(w, text)
		}
	}
	for name, c := range map[string]struct {
		h        http.HandlerFunc
		measured bool
		usd      float64
	}{
		"cut after the start":   {cut(start), false, 0.01},
		"cut after a figure":    {cut(start + "data: {\"usage\":{\"output_tokens\":2}}\n\n"), false, 0.01},
		"ends after the start":  {answer("text/event-stream", start), false, 0.01},
		"no answer":             {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, false, 0.01},
		"negative":              {answer("application/json", `{"usage":{"input_tokens":-5,"output_tokens":-5}}`), false, 0.01},
		"control: whole answer": {answer("text/event-stream", start+"data: {\"usage\":{\"output_tokens\":2}}\n\n"), true, 30 / 1e6},
		"control: cache for one hour": {answer("text/event-stream", "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0,\"output_tokens\":0,\"cache_creation_input_tokens\":100,\"cache_creation\":{\"ephemeral_1h_input_tokens\":100}}}}\n\n"+
			"data: {\"usage\":{\"output_tokens\":2,\"cache_creation_input_tokens\":100}}\n\n"), true, 220 / 1e6},
		"control: cache writing": {answer("application/json", `{"usage":{"prompt_tokens":100,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":80}}}`), true, 120 / 1e6},
	} {
		server := httptest.NewServer(c.h)
		var got []Event
		m, err := NewModel(Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL, Price: price, LimitUSD: 1}, func(e Event) {
			if e.Type == "usage" {
				got = append(got, e)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() { // the server of the proxy catches it and cuts the connection
				if p := recover(); p != nil && p != http.ErrAbortHandler {
					panic(p)
				}
			}()
			m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"max_tokens":1000}`)))
		}()
		server.Close()
		if len(got) != 1 || got[0].Measured != c.measured || got[0].USD < c.usd*0.999 || c.measured && got[0].USD > c.usd*1.001 || m.reserved > 1e-12 {
			t.Errorf("%s: %+v, still reserved %v", name, got, m.reserved)
		}
	}
	// A server that was never reached costs nothing.
	server := httptest.NewServer(nil)
	server.Close()
	m, _ := NewModel(Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL, Price: price, LimitUSD: 1}, func(e Event) {
		if e.Type == "usage" {
			t.Errorf("%+v", e)
		}
	})
	m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`)))
	if m.spent != 0 || m.reserved > 1e-12 {
		t.Error(m.spent, m.reserved)
	}
}

// A worker that hangs up does not stop the call, and a call that is still open at the end counts.
func TestWorkerHangsUp(t *testing.T) {
	arrived, release, cancelled := make(chan struct{}), make(chan struct{}), atomic.Bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(arrived)
		select {
		case <-r.Context().Done():
			cancelled.Store(true)
		case <-release:
			io.WriteString(w, `{"usage":{"input_tokens":1,"output_tokens":7}}`)
		}
	}))
	defer server.Close()
	events := make(chan Event, 4)
	m, _ := NewModel(Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL, Price: Price{Input: 1, Output: 10}, LimitUSD: 1}, func(e Event) { events <- e })
	proxy := httptest.NewServer(m)
	defer proxy.Close()
	worker := &http.Client{Transport: &http.Transport{}}
	go worker.Post(proxy.URL+"/v1/messages", "", strings.NewReader(`{"max_tokens":1000}`))
	<-arrived
	proxy.CloseClientConnections()
	m.close() // the router stops the proxy now
	if e := <-events; e.USD < 0.01 || e.Measured {
		t.Errorf("open call: %+v", e)
	}
	close(release)
	select {
	case e := <-events:
		if e.OutputTokens != 7 || cancelled.Load() {
			t.Errorf("%+v, cancelled %v", e, cancelled.Load())
		}
	case <-time.After(10 * time.Second):
		t.Error("the call was not counted")
	}
}

func TestNoCredentialInErrors(t *testing.T) {
	session := "FAKE-session" + "-token-0123456789"
	for _, status := range []int{400, 429, 500} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, "debug "+r.Header.Get("Authorization")+r.Header.Get("X-Amz-Security-Token"))
		}))
		for name, key := range map[string]string{"signed": "AKIDEXAMPLE:fake/secret:" + session, "bearer": session} {
			m, err := NewModel(Upstream{Provider: "bedrock", Key: key, Model: "m", URL: "https://bedrock-runtime.eu-west-1.amazonaws.com"}, func(Event) {})
			if err != nil {
				t.Fatal(err)
			}
			m.base.Scheme, m.base.Host = "http", strings.TrimPrefix(server.URL, "http://")
			w := httptest.NewRecorder()
			m.ServeHTTP(w, httptest.NewRequest("POST", "/model/x/converse", strings.NewReader(`{}`)))
			if w.Code != 502 || strings.Contains(w.Body.String(), session) || strings.Contains(w.Body.String(), "AWS4") {
				t.Errorf("%s, %d: %d %s", name, status, w.Code, w.Body)
			}
		}
		server.Close()
	}
	// Control: an ordinary error text reaches the harness, which needs it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, "prompt is too long")
	}))
	defer server.Close()
	m, _ := NewModel(Upstream{Provider: "anthropic", Key: fakeKey, Model: "m", URL: server.URL}, func(Event) {})
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`)))
	if w.Code != 400 || w.Body.String() != "prompt is too long" {
		t.Error(w.Code, w.Body)
	}
}
