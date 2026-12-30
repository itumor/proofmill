package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTheLimitsOfTheServerAreReported(t *testing.T) {
	for name, c := range map[string]struct {
		path   string
		status int
		send   bool
		want   int
	}{
		"an answer":      {"/v1/messages", 200, true, 1},
		"too many calls": {"/v1/messages", 429, true, 1},
		"no headers":     {"/v1/messages", 200, false, 0},
		"counted tokens": {"/v1/messages/count_tokens", 200, true, 0},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Anthropic-Organization-Id", "org-of-somebody")
			if c.send {
				w.Header().Set("Anthropic-Ratelimit-Requests-Limit", "50")
				w.Header().Set("Anthropic-Ratelimit-Requests-Remaining", "20")
			}
			w.WriteHeader(c.status)
			io.WriteString(w, `{"usage":{"input_tokens":1,"output_tokens":1}}`)
		}))
		var events []Event
		m, err := NewModel(Upstream{Provider: "anthropic", URL: server.URL, Model: "m", Key: fakeKey, LimitUSD: 100}, func(e Event) { events = append(events, e) })
		if err != nil {
			t.Fatal(err)
		}
		m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", c.path, strings.NewReader(`{"model":"m","max_tokens":5,"messages":[]}`)))
		server.Close()
		n := 0
		for _, e := range events {
			if n += len(e.Quota); len(e.Quota) == 1 && (e.Quota[0].Provider != "anthropic/m" || e.Quota[0].Percent() != 60) {
				t.Errorf("%s: %+v", name, e.Quota)
			}
		}
		if b, _ := json.Marshal(events); n != c.want || strings.Contains(string(b), "somebody") || strings.Contains(string(b), fakeKey) {
			t.Errorf("%s: %s", name, b)
		}
	}
}
