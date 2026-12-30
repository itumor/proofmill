package proxy

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	question = `{"messages":[{"role":"user","content":"hello"}],"max_tokens":1000}`
	answer   = `{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50}}`
)

// chained starts a proxy with the models first and second. The server answers a call for first with
// the function, and any other with 200.
func chained(t *testing.T, up Upstream, first http.HandlerFunc) (m *Model, proxy string, models func() []string, events func() []Event) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	var list []Event
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Model == "" { // bedrock has it in the path
			in.Model = strings.Split(r.URL.Path, "/")[2]
		}
		mu.Lock()
		asked = append(asked, in.Model)
		mu.Unlock()
		if in.Model == "first" {
			first(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	up.Model, up.Key = "first", fakeKey
	if up.Provider == "" {
		up.Provider, up.URL = "openai", server.URL+"/v1"
	}
	if up.Price == (Price{}) {
		up.Price = Price{Input: 1, Output: 1, CacheRead: 1, CacheWrite: 1}
	}
	if up.LimitUSD == 0 {
		up.LimitUSD = 100
	}
	m, err := NewModel(up, func(e Event) { mu.Lock(); list = append(list, e); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	m.base, _ = url.Parse(server.URL + m.base.Path)
	p := httptest.NewServer(m)
	t.Cleanup(p.Close)
	return m, p.URL, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(asked) },
		func() []Event { mu.Lock(); defer mu.Unlock(); return slices.Clone(list) }
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, `{"error":{"message":"from the first"}}`)
	}
}

var second = []Entry{{Model: "second", Price: Price{Input: 10, Output: 20, CacheRead: 10, CacheWrite: 10}}}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestFailoverAfter529(t *testing.T) {
	for _, code := range []int{529, 500, 502, 503, 504} {
		m, proxy, models, events := chained(t, Upstream{Next: second}, status(code))
		got, body := post(t, proxy+"/v1/chat/completions", question)
		if got != 200 || body != answer {
			t.Errorf("%d: the worker got %d %s", code, got, body)
		}
		if want := []string{"first", "second"}; !slices.Equal(models(), want) {
			t.Errorf("%d: asked %v", code, models())
		}
		const usd = (100*10 + 50*20) / 1e6 // at the price of the second
		if e := events(); len(e) != 1 || e[0].Type != "usage" || !e[0].Measured || !near(e[0].USD, usd) {
			t.Errorf("%d: %+v", code, e)
		}
		if !near(m.spent, usd) || !near(m.reserved, 0) {
			t.Errorf("%d: spent %v, reserved %v", code, m.spent, m.reserved)
		}
	}
}

func TestFailoverAfterTimeout(t *testing.T) {
	over := make(chan struct{})
	m, proxy, models, events := chained(t, Upstream{Next: second}, func(http.ResponseWriter, *http.Request) { <-over })
	t.Cleanup(func() { close(over) }) // before the server closes, which waits for its calls
	m.wait = 100 * time.Millisecond
	code, body := post(t, proxy+"/v1/chat/completions", question)
	if code != 200 || body != answer || !slices.Equal(models(), []string{"first", "second"}) {
		t.Fatal(code, body, models())
	}
	_, most, err := m.prepare([]byte(question), "/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	e := events()
	if len(e) != 2 || e[0].Type != "usage" || e[0].Measured || !near(e[0].USD, most) || !e[1].Measured || !near(e[1].USD, 2000/1e6) {
		t.Errorf("the call that ran out of time must count at its highest price %v: %+v", most, e)
	}
	if !near(m.reserved, 0) {
		t.Error("still reserved:", m.reserved)
	}
}

func TestNoFailoverAfterRefusal(t *testing.T) {
	for code, want := range map[int]int{400: 400, 401: 502, 403: 502, 404: 404, 429: 429} {
		_, proxy, models, _ := chained(t, Upstream{Next: second}, status(code))
		if got, body := post(t, proxy+"/v1/chat/completions", question); got != want || !slices.Equal(models(), []string{"first"}) {
			t.Errorf("%d: the worker got %d %s, asked %v", code, got, body, models())
		}
	}
}

func TestNoNextModel(t *testing.T) {
	_, proxy, models, _ := chained(t, Upstream{}, status(529))
	if got, body := post(t, proxy+"/v1/chat/completions", question); got != 529 || !strings.Contains(body, "from the first") || len(models()) != 1 {
		t.Error("without a second model:", got, body, models())
	}
	// Half an answer went out, so it is too late for another model.
	_, proxy, models, _ = chained(t, Upstream{Next: second}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "half")
	})
	resp, err := http.Post(proxy+"/v1/chat/completions", "application/json", strings.NewReader(question))
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil || len(models()) != 1 {
		t.Error("a broken answer:", err, models())
	}
}

// Each model needs room below the limit for its own highest price. One that is too dear does not end
// the job, because the first may work again soon.
func TestFailoverKeepsTheLimit(t *testing.T) {
	dear := []Entry{{Model: "second", Price: Price{Input: 1e5, Output: 1e5}}}
	m, proxy, models, events := chained(t, Upstream{Next: dear, LimitUSD: 1}, status(529))
	got, body := post(t, proxy+"/v1/chat/completions", question)
	if got != 529 || !strings.Contains(body, "from the first") || len(models()) != 1 {
		t.Error(got, body, models())
	}
	if slices.ContainsFunc(events(), func(e Event) bool { return e.Type == "limit" }) || !near(m.reserved, 0) || !near(m.spent, 0) {
		t.Error(events(), m.reserved, m.spent)
	}
}

// The router is asked before each call that costs money.
func TestFailoverAsksAgain(t *testing.T) {
	m, proxy, models, _ := chained(t, Upstream{Next: second}, status(529))
	asked := 0
	m.may = func() bool { asked++; return asked < 2 }
	if got, body := post(t, proxy+"/v1/chat/completions", question); got != 403 || !strings.Contains(body, "the job is over") || len(models()) != 1 || !near(m.reserved, 0) {
		t.Error(got, body, models(), m.reserved)
	}
}

// Bedrock names the model in the path and signs it.
func TestFailoverChangesThePath(t *testing.T) {
	up := Upstream{Provider: "bedrock", URL: "https://bedrock-runtime.eu-west-1.amazonaws.com", Next: second}
	_, proxy, models, _ := chained(t, up, status(503))
	if got, body := post(t, proxy+"/model/any/converse", `{"messages":[],"inferenceConfig":{"maxTokens":10}}`); got != 200 || !slices.Equal(models(), []string{"first", "second"}) {
		t.Error(got, body, models())
	}
}

// The body for the next model is made from the one for the first, so a second pass must change nothing.
func TestReshapeKeepsTheRequest(t *testing.T) {
	for _, c := range []struct{ provider, path, body string }{
		{"openai", "/v1/chat/completions", `{"messages":[],"stream":true,"max_tokens":7}`},
		{"openai", "/v1/chat/completions", `{"messages":[]}`},
		{"openai-compatible", "/v1/chat/completions", `{"messages":[],"stream":true}`},
		{"openai", "/v1/responses", `{"input":"x","stream":true,"reasoning":{"effort":"low"}}`},
		{"anthropic", "/v1/messages", `{"messages":[],"max_tokens":9,"anthropic_beta":["effort-1","other"]}`},
		{"vertex", "/v1/messages", `{"messages":[],"max_tokens":9,"stream":true}`},
	} {
		price := Price{Input: 1, Output: 2}
		up := Upstream{Provider: c.provider, URL: "https://x.test/v1/projects/p/locations/l", Key: fakeKey, Model: "same", Price: price, Next: []Entry{{"same", price}}}
		m, err := NewModel(up, nil)
		if err != nil {
			t.Fatal(err)
		}
		path, plain := c.path, c.provider == "vertex"
		if plain {
			path = m.vertex([]byte(c.body))
		} else {
			path, _ = m.target(path)
		}
		body, usd, err := m.prepare([]byte(c.body), path)
		if err != nil {
			t.Fatal(err)
		}
		to, again, dollars, err := m.reshape(m.next[0], c.path, body, plain)
		if err != nil || to != path || string(again) != string(body) || dollars != usd {
			t.Errorf("%s %s: %s %s %v, want %s %s %v (%v)", c.provider, c.path, to, again, dollars, path, body, usd, err)
		}
	}
}
