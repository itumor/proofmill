package cli

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/checks"
)

const goodTwin = `{"host": "api.example.com", "routes": [
	{"path": "/v1/rates?day=1", "status": 200, "content_type": "application/json", "body": "{\"eur\": 1.1}"},
	{"method": "POST", "path": "/v1/orders", "status": 201},
	{"path": "/v1/a%20b", "status": 404, "body": "gone"}]}`

// twins writes a repo with one declared host and the given files.
func twins(t *testing.T, files map[string]string) (repo string) {
	t.Helper()
	repo = t.TempDir()
	dir := filepath.Join(repo, ".proofmill", "twins")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"hosts.json": `["api.example.com"]`}
	maps.Copy(all, files)
	for name, text := range all {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func TestTwinsAnswer(t *testing.T) {
	repo := twins(t, map[string]string{"rates.json": goodTwin})
	code, out := capture(t, "twins", "check", repo)
	if want := "api.example.com GET /v1/a%20b 404\napi.example.com GET /v1/rates?day=1 200\napi.example.com POST /v1/orders 201\n"; code != 0 || out != want {
		t.Fatalf("exit code %d, output %q, want %q", code, out, want)
	}

	stand, refused, err := checks.ReadTwins(repo)
	if err != nil || len(refused) > 0 {
		t.Fatal(refused, err)
	}
	server := httptest.NewServer(stand)
	defer server.Close()
	for _, c := range []struct {
		method, host, path string
		status             int
		kind, body         string
		missed             int64
	}{
		{"GET", "api.example.com", "/v1/rates?day=1", 200, "application/json", `{"eur": 1.1}`, 0},
		{"GET", "API.example.com:8443", "/v1/rates?day=1", 200, "application/json", `{"eur": 1.1}`, 0},
		{"POST", "api.example.com", "/v1/orders", 201, "", "", 0},
		{"GET", "api.example.com", "/v1/a%20b", 404, "", "gone", 0}, // recorded, so not counted
		{"GET", "api.example.com", "/v1/other", 404, "text/plain; charset=utf-8", "no route is recorded for this request\n", 1},
		{"GET", "api.example.com", "/v1/rates?day=2", 404, "text/plain; charset=utf-8", "no route is recorded for this request\n", 2},
		{"GET", "api.example.com", "/v1/orders", 404, "text/plain; charset=utf-8", "no route is recorded for this request\n", 3},
		{"GET", "other.example.com", "/v1/rates?day=1", 404, "text/plain; charset=utf-8", "no route is recorded for this request\n", 4},
	} {
		req, err := http.NewRequestWithContext(t.Context(), c.method, server.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = c.host
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if kind := res.Header.Get("Content-Type"); res.StatusCode != c.status || kind != c.kind || string(body) != c.body || stand.Missed() != c.missed {
			t.Errorf("%s %s%s: %d %q %q, missed %d", c.method, c.host, c.path, res.StatusCode, kind, body, stand.Missed())
		}
	}
}

func TestTwinsRefuse(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("a1", 20)
	route := func(fields string) string {
		return `{"host": "api.example.com", "routes": [{` + fields + `}]}`
	}
	for name, c := range map[string]struct{ text, want string }{
		"undeclared host":     {`{"host": "evil.example.com", "routes": [{"path": "/", "status": 200}]}`, `the host "evil.example.com" is not declared`},
		"forged line":         {`{"host": "x\napi.example.com GET /forged 200", "routes": []}`, `the host "x\napi.example.com GET /forged 200" is not declared`},
		"no JSON":             {`host: api.example.com`, "not one JSON document"},
		"two documents":       {goodTwin + goodTwin, "not one JSON document"},
		"too deep":            {strings.Repeat("[", 20000) + strings.Repeat("]", 20000), "not one JSON document"},
		"not UTF-8":           {route(`"path": "/", "status": 200, "body": "` + "\xff" + `"`), "not UTF-8"},
		"unknown field":       {route(`"path": "/", "status": 200, "delay": 1`), `unknown field "delay"`},
		"field twice":         {route(`"path": "/", "status": 200, "Status": 201`), "there twice"},
		"too large":           {goodTwin + strings.Repeat(" ", 1<<20), "larger than"},
		"no routes":           {`{"host": "api.example.com"}`, "no routes"},
		"no status":           {route(`"path": "/"`), "status must be"},
		"status 1000":         {route(`"path": "/", "status": 1000`), "status must be"},
		"body with 204":       {route(`"path": "/", "status": 204, "body": "x"`), "has no body"},
		"no path":             {route(`"status": 200`), "path must"},
		"address as path":     {route(`"path": "https://api.example.com/", "status": 200`), "path must"},
		"line break in path":  {route(`"path": "/a\nb", "status": 200`), "path must"},
		"space in path":       {route(`"path": "/a?b c", "status": 200`), "path must"},
		"turned text in path": {route(`"path": "/a?b=\u202e", "status": 200`), "path must"},
		"bad method":          {route(`"method": "GET /x", "path": "/", "status": 200`), "method must"},
		"bad type":            {route(`"path": "/", "status": 200, "content_type": "a b"`), "content_type"},
		"route twice":         {route(`"path": "/", "status": 200}, {"method": "GET", "path": "/", "status": 500`), "route 2: another route"},
		"token in body":       {route(`"path": "/", "status": 200, "body": "` + token + `"`), "it holds a GitHub token"},
		"escaped token":       {route(`"path": "/", "status": 200, "body": "\u0067` + token[1:] + `"`), "it holds a GitHub token"},
		"password in body":    {route(`"path": "/", "status": 200, "body": "{\"access_token\": \"` + strings.Repeat("a1", 10) + `\"}"`), "it holds a password or token"},
		"token in path":       {route(`"path": "/?access_token=` + strings.Repeat("a1", 10) + `", "status": 200`), "it holds a password or token"},
		"encoded token":       {route(`"path": "/%67` + token[1:] + `", "status": 200`), "it holds a GitHub token"},
		"token behind ;":      {route(`"path": "/?a=1;access_token=` + strings.Repeat("a1", 10) + `", "status": 200`), "path must"},
		"token as field":      {route(`"path": "/", "status": 200, "` + token + `": 1`), "text withheld"},
		"token as host":       {`{"host": "` + token + `", "routes": []}`, "text withheld"},
	} {
		t.Run(name, func(t *testing.T) {
			// The good file is the control: it still counts, and no route of the other one does.
			code, out := capture(t, "twins", "check", twins(t, map[string]string{"a.json": goodTwin, "b.json": c.text}))
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if code == 0 || len(lines) != 4 || !strings.HasPrefix(lines[3], "refused .proofmill/twins/b.json: ") || !strings.Contains(lines[3], c.want) {
				t.Errorf("exit code %d, output:\n%s", code, out)
			}
			if strings.Contains(out, token) || strings.Contains(out, strings.Repeat("a1", 10)) {
				t.Error("the output holds the token")
			}
		})
	}

	t.Run("same route in two files", func(t *testing.T) {
		if code, out := capture(t, "twins", "check", twins(t, map[string]string{"a.json": goodTwin, "b.json": goodTwin})); code == 0 || !strings.Contains(out, "b.json: route 1: another route") {
			t.Errorf("exit code %d, output:\n%s", code, out)
		}
	})
	t.Run("token in a file name", func(t *testing.T) {
		if code, out := capture(t, "twins", "check", twins(t, map[string]string{token + ".JSON": "x"})); code == 0 || strings.Contains(out, token) || !strings.Contains(out, "text withheld") {
			t.Errorf("exit code %d, output:\n%s", code, out)
		}
	})
	t.Run("too many files", func(t *testing.T) {
		files := map[string]string{}
		for i := range 101 {
			files[fmt.Sprint(i, ".json")] = goodTwin
		}
		if _, _, err := checks.ReadTwins(twins(t, files)); err == nil || !strings.Contains(err.Error(), "more than 100") {
			t.Error(err)
		}
	})
	t.Run("line break in a file name", func(t *testing.T) {
		if code, out := capture(t, "twins", "check", twins(t, map[string]string{"a\nb.json": goodTwin + "x"})); code == 0 || out != "refused .proofmill/twins/a\uFFFDb.json: it is not one JSON document\n" {
			t.Errorf("exit code %d, output:\n%s", code, out)
		}
	})
}

func TestTwinsStayInTheFolder(t *testing.T) {
	outside := twins(t, map[string]string{"rates.json": goodTwin})
	from := filepath.Join(outside, ".proofmill", "twins")

	repo := twins(t, nil)
	if err := os.Symlink(filepath.Join(from, "rates.json"), filepath.Join(repo, ".proofmill", "twins", "rates.json")); err != nil {
		t.Fatal(err)
	}
	if code, out := capture(t, "twins", "check", repo); code == 0 || !strings.Contains(out, "rates.json: it is not a regular file") {
		t.Errorf("a linked file: exit code %d, output:\n%s", code, out)
	}

	repo = t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".proofmill"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(from, filepath.Join(repo, ".proofmill", "twins")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := checks.ReadTwins(repo); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Errorf("a linked folder: %v", err)
	}
}

func TestTwinsNeedDeclaredHosts(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no route file":    {},
		"no JSON":          {"a.json": goodTwin, "hosts.json": "api.example.com"},
		"host with a port": {"a.json": goodTwin, "hosts.json": `["api.example.com:443"]`},
		"forged line":      {"a.json": goodTwin, "hosts.json": `["api.example.com", "x\ny"]`},
	} {
		if _, _, err := checks.ReadTwins(twins(t, files)); err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %v", name, err)
		}
	}
	repo := twins(t, map[string]string{"a.json": goodTwin})
	if err := os.Remove(filepath.Join(repo, ".proofmill", "twins", "hosts.json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"check", repo}, {"check"}, {"check", "--all"}, {"list", repo}, {"check", repo, "more"}} {
		if code, out := capture(t, append([]string{"twins"}, args...)...); code == 0 || out != "" {
			t.Errorf("%q: exit code %d, output %q", args, code, out)
		}
	}
}
