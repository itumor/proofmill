package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Real model servers. Set the variables of a row to test it. Each sends one short request that is
// paid for, and one with a wrong key.
var liveModels = map[string]struct {
	provider, key, url, model string // the last three are names of variables
	path, body                string
}{
	"Anthropic": {"anthropic", "PROOFMILL_ANTHROPIC_KEY", "", "PROOFMILL_ANTHROPIC_MODEL",
		"/v1/messages", `{"max_tokens":32,"messages":[{"role":"user","content":"Say hi"}]}`},
	// A model that thinks may use up the limit first. This API then still answers with 200.
	"OpenAI": {"openai", "PROOFMILL_OPENAI_KEY", "", "PROOFMILL_OPENAI_MODEL",
		"/v1/responses", `{"max_output_tokens":32,"input":"Say hi"}`},
	"Bedrock": {"bedrock", "PROOFMILL_BEDROCK_KEY", "PROOFMILL_BEDROCK_URL", "PROOFMILL_BEDROCK_MODEL",
		"/model/any/converse", `{"inferenceConfig":{"maxTokens":32},"messages":[{"role":"user","content":[{"text":"Say hi"}]}]}`},
	"Vertex": {"vertex", "PROOFMILL_VERTEX_KEY", "PROOFMILL_VERTEX_URL", "PROOFMILL_VERTEX_MODEL",
		"/v1/messages", `{"max_tokens":32,"messages":[{"role":"user","content":"Say hi"}]}`},
}

type starter func(Upstream, func(Event)) (*Model, error)

// askLive sends the request of a row through the proxy, with the right key and then with a wrong one.
func askLive(name string, start starter) error {
	s := liveModels[name]
	ask := func(key string) (code int, text string, events []Event, err error) {
		up := Upstream{Provider: s.provider, Key: key, Model: os.Getenv(s.model)} // no price: only the tokens are of interest
		if s.url != "" {
			up.URL = os.Getenv(s.url)
		}
		var mu sync.Mutex
		m, err := start(up, func(e Event) { mu.Lock(); events = append(events, e); mu.Unlock() })
		if err != nil {
			return 0, "", nil, err
		}
		p := httptest.NewServer(m)
		defer p.Close()
		resp, err := (&http.Client{Timeout: 2 * time.Minute}).Post(p.URL+s.path, "application/json", strings.NewReader(s.body))
		if err != nil {
			return 0, "", nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body) // it ends after the usage is reported
		mu.Lock()
		defer mu.Unlock()
		return resp.StatusCode, string(b), slices.Clone(events), err
	}
	code, text, events, err := ask(os.Getenv(s.key))
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("status %d: %s", code, text) // the proxy takes the key out of it
	}
	if len(events) != 1 || events[0].Type != "usage" || !events[0].Measured || events[0].InputTokens < 1 || events[0].OutputTokens < 1 {
		return fmt.Errorf("the usage was not measured: %+v", events)
	}
	code, _, events, err = ask("not-the-key")
	if err != nil {
		return err
	}
	// The answer has to come from the model server. A lost connection is no refusal.
	if code == http.StatusOK || len(events) != 1 || events[0].Type != "refused" || !strings.Contains(events[0].Text, "answered with status 4") {
		return fmt.Errorf("a wrong key was not refused: status %d, %+v", code, events)
	}
	return nil
}

func TestLiveModels(t *testing.T) {
	for name, s := range liveModels {
		t.Run(name, func(t *testing.T) {
			var missing []string
			for _, v := range []string{s.key, s.url, s.model} {
				if v != "" && os.Getenv(v) == "" {
					missing = append(missing, v)
				}
			}
			if len(missing) > 0 {
				t.Skip("UNPROVEN: set", strings.Join(missing, ", "))
			}
			if err := askLive(name, NewModel); err != nil {
				t.Error(err)
			}
		})
	}
}

// The same test on stubs, so that it works on the day when somebody sets a variable.
func TestLiveModelsOnStubs(t *testing.T) {
	const key, pair = "right-" + "key", "AKIDEXAMPLE:" + "fake/secret"
	for name, c := range map[string]struct{ key, url, path, header, want, limit, usage string }{
		"Anthropic": {key, "", "/v1/messages", "X-Api-Key", key, "max_tokens", `"input_tokens":3,"output_tokens":2`},
		"OpenAI":    {key, "", "/v1/responses", "Authorization", "Bearer " + key, "max_output_tokens", `"input_tokens":3,"output_tokens":2`},
		"Bedrock": {pair, "https://bedrock-runtime.eu-west-1.amazonaws.com", "/model/the-model/converse", "Authorization", "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/",
			"inferenceConfig", `"inputTokens":3,"outputTokens":2`},
		"Vertex": {key, "https://eu-aiplatform.example.com/v1/projects/p/locations/eu", "/v1/projects/p/locations/eu/publishers/anthropic/models/the-model:rawPredict",
			"Authorization", "Bearer " + key, "max_tokens", `"input_tokens":3,"output_tokens":2`},
	} {
		s := liveModels[name]
		t.Setenv(s.key, c.key)
		t.Setenv(s.model, "the-model")
		if s.url != "" {
			t.Setenv(s.url, c.url)
		}
		for kind, wrong := range map[string]string{"good": "", "no usage": "not measured", "any key works": "wrong key was not refused", "away": "status 502"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var in map[string]any
					json.NewDecoder(r.Body).Decode(&in)
					switch {
					case kind == "away":
						panic(http.ErrAbortHandler)
					case r.URL.Path != c.path || in[c.limit] == nil:
						w.WriteHeader(http.StatusNotFound)
					case kind != "any key works" && !strings.HasPrefix(r.Header.Get(c.header), c.want):
						w.WriteHeader(http.StatusUnauthorized)
					case kind == "no usage":
						io.WriteString(w, `{}`)
					default:
						io.WriteString(w, `{"usage":{`+c.usage+`}}`)
					}
				}))
				defer server.Close()
				err := askLive(name, func(up Upstream, report func(Event)) (*Model, error) {
					m, err := NewModel(up, report)
					if err != nil {
						return nil, err
					}
					there, err := url.Parse(server.URL)
					if err != nil || m.base.Scheme != "https" {
						return nil, errors.Join(err, fmt.Errorf("the real address is %s", m.base))
					}
					m.base.Scheme, m.base.Host = there.Scheme, there.Host // the path of the real address stays
					return m, nil
				})
				if wrong == "" && err != nil || wrong != "" && (err == nil || !strings.Contains(err.Error(), wrong)) {
					t.Errorf("want %q: %v", wrong, err)
				}
			})
		}
	}
}
