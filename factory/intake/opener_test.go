package intake

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// The shapes are those of https://docs.gitlab.com/api/issues/ and of the API page of a Gitea server.
func TestOpenATicket(t *testing.T) {
	const text = "proofmill repairs x.\n\nmore"
	for _, typ := range []string{"gitlab", "gitea"} {
		var posts []map[string]any
		list, code := []any{}, 201
		place := map[string]string{"gitlab": "/api/v4/projects/acme%2Fapp/", "gitea": "/api/v1/repos/acme/app/"}[typ]
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
			switch call := r.Method + " " + strings.TrimPrefix(r.URL.EscapedPath(), place); {
			case call == "GET issues":
				reply(200, list)
			case call == "GET labels" && r.URL.Query().Get("page") == "1":
				reply(200, []any{map[string]any{"id": 4, "name": "Factory"}, map[string]any{"id": 5, "name": "app"}})
			case call == "GET labels":
				reply(200, []any{})
			case call == "POST issues":
				var in map[string]any
				json.NewDecoder(r.Body).Decode(&in)
				posts = append(posts, in)
				if typ == "gitlab" {
					reply(code, map[string]any{"web_url": "https://x/9", "labels": []string{"factory", "app"}})
				} else {
					reply(code, map[string]any{"html_url": "https://x/9", "labels": []any{map[string]any{"name": "Factory"}, map[string]any{"name": "app"}}})
				}
			default:
				reply(404, nil)
			}
		}))
		defer s.Close()
		t.Setenv("PROOFMILL_TEST_OPEN", "fake")
		r := config.Route{}
		r.From.Connection, r.From.Labels, r.To.Connection, r.To.Repos = "c", []string{"factory", "app"}, "c", []string{"acme/app"}
		conn := config.Connection{Type: typ, URL: s.URL, Path: "acme/app", Token: "env:PROOFMILL_TEST_OPEN"}
		in, err := newTracker(ports.Env{Config: &config.Config{Routes: []config.Route{r}, Connections: map[string]config.Connection{"c": conn}}, Route: r}, conn)
		if err != nil {
			t.Fatal(err)
		}
		address, err := in.Open(t.Context(), "Repair", text)
		if err != nil || address != "https://x/9" || len(posts) != 1 {
			t.Fatal(typ, address, err, posts)
		}
		if typ == "gitlab" && (posts[0]["description"] != text || posts[0]["labels"] != "factory,app") {
			t.Error(posts)
		}
		if ids, _ := posts[0]["labels"].([]any); typ == "gitea" && (posts[0]["body"] != text || len(ids) != 2 || ids[0] != 4.0) {
			t.Error(posts)
		}
		// It is there already.
		if typ == "gitlab" {
			list = []any{map[string]any{"web_url": "https://x/3", "description": text, "labels": []string{"proofmill-review"}}}
		} else {
			list = []any{map[string]any{"html_url": "https://x/3", "body": text, "labels": []any{map[string]any{"name": "proofmill-done"}}, "pull_request": nil}}
		}
		if address, err := in.Open(t.Context(), "Repair", text); err != nil || address != "https://x/3" || len(posts) != 1 {
			t.Error(typ, address, err, len(posts))
		}
		list = []any{}
		for code = range map[int]bool{403: true, 500: false, 429: false} {
			if _, err := in.Open(t.Context(), "Repair", text); err == nil || errors.Is(err, ports.ErrNoTicket) != (code == 403) {
				t.Error(typ, code, err)
			}
		}
		if len(posts) != 4 {
			t.Errorf("%s: a write was tried again: %d", typ, len(posts))
		}
	}
}
