package afterwards

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
)

func init() {
	// The builtin watch without the pause between two tries.
	ports.Register("after_merge", "expect-test", func(e ports.Env) (Watcher, error) {
		w, err := newBuiltin(e)
		if err == nil {
			w.(*builtin).retry = time.Millisecond
		}
		return w, err
	})
}

// page serves one answer and counts how often it was asked.
func page(t *testing.T, status int, body string) (string, *atomic.Int32) {
	t.Helper()
	asked := new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s.URL, asked
}

func TestExpectedText(t *testing.T) {
	for name, c := range map[string]struct {
		status             int
		body, expect, want string
		detail             string
		tries              int32
	}{
		"with the text":         {200, "all is ready now", "ready", "healthy", "status 200", 1},
		"without the text":      {200, "under\n  maintenance", "ready", "broken", "status 200, expected text: ready, seen text: under maintenance", 3},
		"other capitals":        {200, "Ready", "ready", "broken", "status 200, expected text: ready, seen text: Ready", 3},
		"empty answer":          {200, "", "ready", "broken", "status 200, expected text: ready, seen text: (empty)", 3},
		"text after the cut":    {200, strings.Repeat("x", 3*excerptBytes) + "ready", "ready", "healthy", "status 200", 1},
		"long answer":           {200, strings.Repeat("x", 3*excerptBytes), "ready", "broken", "status 200, expected text: ready, seen text: " + strings.Repeat("x", excerptBytes) + " [cut]", 3},
		"text in a bad answer":  {500, "ready", "ready", "broken", "500 Internal Server Error", 3},
		"no expect":             {200, "under maintenance", "", "healthy", "status 200", 1},
		"no expect, other 2xx":  {202, "", "", "healthy", "status 202", 1},
		"no expect, bad answer": {500, "ready", "", "broken", "500 Internal Server Error", 3},
	} {
		t.Run(name, func(t *testing.T) {
			url, asked := page(t, c.status, c.body)
			out := watch(t, &builtin{forge: &fakeForge{}}, time.Now(), Target{Kind: "http", Ref: url, Expect: c.expect})
			if out.State != c.want || out.Signals[0].OK != (c.want == "healthy") || out.Signals[0].Detail != url+": "+c.detail {
				t.Errorf("%+v", out)
			}
			if n := asked.Load(); n != c.tries {
				t.Errorf("%d tries, want %d", n, c.tries)
			}
		})
	}
}

// afterMerge runs `after-merge JOB` for a merged job with one http target. It returns what the command
// printed, the audit log and the text of the reverts.
func afterMerge(t *testing.T, body, expect string) (printed, log, reverts string) {
	t.Helper()
	x, _, _ := after(t, time.Hour)
	url, _ := page(t, 200, body)
	x.env.Config.Features["after_merge"] = config.Feature{On: true, Settings: map[string]any{"on": true, "provider": "expect-test", "settle_minutes": 0.0,
		"targets": map[string]any{"acme/app": []any{map[string]any{"kind": "http", "ref": url, "expect": expect}}}}}

	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdout := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = stdout }()
	err = command.All["after-merge"].Run(t.Context(), x.env, []string{jobName})
	os.Stdout = stdout
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, p := range x.hub.Pulls["acme/app"] {
		reverts += p.Title + "\n" + p.Body + "\n"
	}
	return read(out.Name()), read(audit.File(x.env.Data)), reverts
}

func TestAfterMergePrintsBothTexts(t *testing.T) {
	printed, log, reverts := afterMerge(t, "under maintenance", "ready")
	const want = "expected text: ready, seen text: under maintenance"
	if !strings.Contains(printed, `"state":"broken"`) || !strings.Contains(printed, `"ok":false`) || !strings.Contains(printed, want) {
		t.Errorf("printed: %s", printed)
	}
	if !strings.Contains(log, want) || !strings.Contains(reverts, want) {
		t.Errorf("the log or the revert does not say why: %s\n%s", log, reverts)
	}
	if printed, _, _ := afterMerge(t, "it is ready", "ready"); !strings.Contains(printed, `"state":"healthy"`) || strings.Contains(printed, "expected text") {
		t.Errorf("with the text: %s", printed)
	}
}

func TestExpectHidesSecrets(t *testing.T) {
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	own := "stub-" + "token" // the one of the forge, which only the factory knows
	const shown = 8          // so much of a secret stands before the cut
	pad := strings.Repeat("x", excerptBytes-shown-1) + " "
	for name, c := range map[string]struct{ body, expect, secret, instead string }{
		"a key":                {"key " + key, "ready", key, "withheld"},
		"a key at the cut":     {pad + key, "ready", key, "withheld"},
		"a key after the cut":  {pad + pad + key, "ready", key, "withheld"},
		"own token":            {"token " + own, "ready", own, "[secret]"},
		"own token at the cut": {pad + own, "ready", own, "[secret]"},
		"a key in the setting": {"under maintenance", key, key, "withheld"},
	} {
		t.Run(name, func(t *testing.T) {
			part := c.secret[:shown]
			if strings.HasSuffix(name, "at the cut") { // control: a check after the cut finds nothing
				if cut := c.body[:excerptBytes]; !strings.Contains(cut, part) || patch.FindSecret([]byte(cut), []string{own}) != "" {
					t.Fatal("the secret is not at the cut")
				}
			}
			printed, log, reverts := afterMerge(t, c.body, c.expect)
			if !strings.Contains(printed, "expected text: ") || !strings.Contains(printed, c.instead) {
				t.Errorf("printed: %s", printed)
			}
			for where, text := range map[string]string{"output": printed, "audit log": log, "revert": reverts} {
				if strings.Contains(text, part) {
					t.Errorf("the %s holds a part of the secret: %s", where, text)
				}
			}
		})
	}

	t.Run("token of Argo CD", func(t *testing.T) {
		token := "argo-" + "value"
		t.Setenv("ARGO", token)
		url, _ := page(t, 200, "token "+token)
		out := watch(t, &builtin{forge: &fakeForge{}, argo: "env:ARGO"}, time.Now(), Target{Kind: "http", Ref: url, Expect: "ready"})
		if d := out.Signals[0].Detail; strings.Contains(d, token) || !strings.Contains(d, "[secret]") {
			t.Error(d)
		}
	})
}

func TestExpectInTheConfig(t *testing.T) {
	load := func(target string) (*config.Config, error) {
		file := filepath.Join(t.TempDir(), "factory.yaml")
		text := "version: 1\nconnections:\n  tickets: { type: file, path: tickets }\n  forge: { type: gitea, url: \"http://127.0.0.1:1\", token: \"env:X\" }\n" +
			"routes:\n  - from: { connection: tickets }\n    to: { connection: forge, repos: [team/shop] }\n" +
			"features:\n  after_merge: { on: true, targets: { team/shop: [" + target + "] } }\n"
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.Load(file)
	}
	for target, want := range map[string]string{
		`{ kind: http, ref: "https://shop.example.com/healthz", expect: "ready" }`: "ready",
		`{ kind: http, ref: "https://shop.example.com/healthz" }`:                  "",
	} {
		c, err := load(target)
		if err != nil {
			t.Fatal(target, err)
		}
		got, err := targetsOf(c.Feature("after_merge"))
		if err != nil || len(got["team/shop"]) != 1 || got["team/shop"][0].Expect != want {
			t.Errorf("%s: %+v %v", target, got, err)
		}
	}
	for _, target := range []string{
		`{ kind: pipeline, ref: main, expect: "ready" }`,
		`{ kind: argocd, ref: "https://argocd.example.com/api/v1/applications/shop", expect: "ready" }`,
		`{ kind: terraform_state, ref: "./plans/shop.json", expect: "ready" }`,
		`{ kind: http, ref: "https://shop.example.com/healthz", expect: "" }`,
		`{ kind: http, ref: "https://shop.example.com/healthz", expect: 1 }`,
	} {
		if _, err := load(target); err == nil {
			t.Errorf("accepted: %s", target)
		}
	}
}
