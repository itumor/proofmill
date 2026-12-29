package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const ask = `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`

// front starts the proxy before a model server of one's own that costs nothing.
func front(t *testing.T, h http.HandlerFunc) (url string, events chan Event) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	events = make(chan Event, 20)
	m, err := NewModel(Upstream{Provider: "openai-compatible", URL: server.URL + "/v1", Model: "m", LimitUSD: 1}, func(e Event) { events <- e })
	if err != nil {
		t.Fatal(err)
	}
	m.patience = 0
	p := httptest.NewServer(m)
	t.Cleanup(p.Close)
	return p.URL + "/v1/chat/completions", events
}

// A model server that dies in the middle of an answer must not look like one that is done, or the
// harness takes half a sentence for the whole work.
func TestBrokenAnswerIsNoAnswer(t *testing.T) {
	for name, breaks := range map[string]bool{"broken": true, "control": false} {
		url, _ := front(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"I will\"}}]}\n\n")
			http.NewResponseController(w).Flush()
			if breaks {
				panic(http.ErrAbortHandler)
			}
		})
		resp, err := http.Post(url, "application/json", strings.NewReader(ask))
		if err != nil {
			t.Fatal(name, err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if (err != nil) != breaks || !strings.Contains(string(b), "I will") {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}

// A person has to learn why the model said nothing: the harness hides it.
func TestModelServerAway(t *testing.T) {
	url, events := front(t, func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	resp, err := http.Post(url, "application/json", strings.NewReader(ask))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for {
		select {
		case e := <-events:
			if e.Type == "refused" && strings.Contains(e.Text, "model server") {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("nobody is told")
		}
	}
}

// A model on a machine of one's own answers one call at a time. A call that nobody waits for any
// more blocks the next try of the harness, and it costs nothing to stop it.
func TestFreeCallEndsWithTheWorker(t *testing.T) {
	begun, ended := make(chan struct{}), make(chan struct{})
	url, _ := front(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // or the server does not see that the caller is gone
		close(begun)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-time.After(5 * time.Second):
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(ask))
	go func() { <-begun; cancel() }()
	http.DefaultClient.Do(req)
	select {
	case <-ended:
	case <-time.After(4 * time.Second):
		t.Error("the model server still works for a worker that is gone")
	}
}

// A client such as nc closes its sending side after the request and still listens. The server sees the
// same as when the client is gone.
func TestAClientThatOnlyListensGetsItsAnswer(t *testing.T) {
	seen := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-seen
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"Done"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer server.Close()
	m, err := NewModel(Upstream{Provider: "openai-compatible", URL: server.URL + "/v1", Model: "m"}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		go func() { <-r.Context().Done(); close(seen) }() // the model answers after the client closed its side
		m.ServeHTTP(w, r)
	}))
	defer p.Close()
	c, err := net.Dial("tcp", p.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /v1/chat/completions HTTP/1.0\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(ask), ask)
	c.(*net.TCPConn).CloseWrite()
	if b, _ := io.ReadAll(c); !strings.Contains(string(b), "200 OK") || !strings.Contains(string(b), "Done") {
		t.Errorf("%s", b)
	}
}

// "needs a url" was the answer to an address that was there and lacked http://.
func TestAWrongAddressIsExplained(t *testing.T) {
	for _, u := range []string{"localhost:11434/v1", "http://me:pass@localhost/v1"} {
		_, err := NewModel(Upstream{Provider: "openai-compatible", URL: u, Model: "m"}, nil)
		if err == nil || !strings.Contains(err.Error(), "such as https://") || strings.Contains(err.Error(), "me:pass") {
			t.Errorf("%s: %v", u, err)
		}
	}
}
