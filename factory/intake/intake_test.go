package intake

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/httpkit"
)

const planLines = "proofmill-plan:\n  scope: s\n  files: [a]\n  risk_class: code\n"

func TestPlanInText(t *testing.T) {
	for name, text := range map[string]string{"markdown": "Hi\r\n```yaml\r\n" + strings.ReplaceAll(planLines, "\n", "\r\n") + "```\r\nbye: x", "jira": "{code}\n" + planLines + "{code}", "plain": planLines} {
		if p, err := planInText(text); err != nil || p == nil || p.Scope != "s" || len(p.Files) != 1 {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	if p, err := planInText("see proofmill-plan: in the docs\n"); p != nil || err != nil {
		t.Error("a mention became a plan", p, err)
	}
	for name, text := range map[string]string{"two plans": planLines + "x\n" + planLines, "unknown field": planLines + "  risk_clas: code\n", "empty": "proofmill-plan:\n"} {
		if p, err := planInText(text); err == nil {
			t.Errorf("%s was accepted: %+v", name, p)
		}
	}
}

func TestKeysDoNotMeet(t *testing.T) {
	seen := map[string]string{}
	long := strings.Repeat("group/", 12)
	for _, project := range []string{"acme/app", "acme/web", long + "a", "x" + long + "a"} {
		tr := &tracker{conn: config.Connection{Type: "gitlab"}, project: project}
		k, err := tr.key("7")
		if err != nil || seen[k] != "" {
			t.Errorf("%s: key %q, also of %q: %v", project, k, seen[k], err)
		}
		seen[k] = project
	}
	if _, err := (&tracker{conn: config.Connection{Type: "jira"}}).key("A-1/../../main"); err == nil {
		t.Error("a key that is no branch name was accepted")
	}
}

func TestSchedule(t *testing.T) {
	defer func() { now = time.Now }()
	file := filepath.Join(t.TempDir(), "a.yaml")
	os.WriteFile(file, nil, 0o600)
	written := time.Date(2026, 3, 4, 1, 0, 0, 0, time.UTC) // Wednesday
	os.Chtimes(file, written, written)
	at := func(when time.Time) string {
		now = func() time.Time { return when }
		tk := ticketFile{Key: "W", Schedule: &schedule{Every: 7 * 24 * time.Hour, At: 3 * time.Hour}}
		if due, err := tk.next(file); err != nil {
			t.Fatal(err)
		} else if !due {
			return ""
		}
		return tk.Key
	}
	for when, want := range map[time.Time]string{
		written.Add(time.Hour):                       "", // not for the Monday before it was written
		time.Date(2026, 3, 9, 2, 59, 0, 0, time.UTC): "",
		time.Date(2026, 3, 9, 3, 0, 0, 0, time.UTC):  "W-20260309-0300",
		time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC): "W-20260309-0300",
		time.Date(2026, 3, 16, 3, 1, 0, 0, time.UTC): "W-20260316-0300",
	} {
		if got := at(when); got != want {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
}

func TestWebhookCannotTakeAnotherKey(t *testing.T) {
	h := receiver{dir: t.TempDir()}
	os.WriteFile(filepath.Join(h.dir, "zz.yaml"), []byte("{key: T-1, title: a, author: ann}"), 0o600)
	for body, ok := range map[string]bool{`{"key":"t-1","title":"x","author":"bot"}`: false, `{"key":"../x","title":"x","author":"bot"}`: false,
		`{"title":"x","author":"bot","schedule":{"every":"1h"}}`: false, `{"title":"x"}`: false, `{"title":"x","author":"ann"}`: true} {
		if created, err := h.store([]byte(body)); created != ok {
			t.Errorf("%s: %v %v", body, created, err)
		}
	}
	list, _ := filepath.Glob(filepath.Join(h.dir, "webhook-*"))
	if len(list) != 1 {
		t.Fatal(list)
	}
	if tk, _ := readTicket(list[0]); tk.Author != "webhook:ann" {
		t.Error("a bot can pose as a person:", tk.Author)
	}
}

// Sortie's adapters have no setting for a private CA, so the default transport carries it.
func TestPrivateCA(t *testing.T) {
	defer func(rt http.RoundTripper) { http.DefaultTransport = rt }(http.DefaultTransport)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("{}")) }))
	defer s.Close()
	get := func() error {
		c := httpkit.NewClient(httpkit.ClientOptions{BaseURL: s.URL, Authorize: func(*http.Request) {},
			ClassifyError: func(*http.Response, string, string) error { return nil }, ClassifyTransport: httpkit.ClassifyTransport})
		_, _, err := c.Get(t.Context(), "/", nil)
		return err
	}
	if get() == nil {
		t.Fatal("control: an unknown CA was accepted")
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600)
	if err := trustCA(file); err != nil {
		t.Fatal(err)
	}
	if err := get(); err != nil {
		t.Error(err)
	}
}

func TestFilters(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	for typ, want := range map[string]string{
		"jira":   `labels = "a" AND labels = "b" AND (component = web)`,
		"github": `label:"b" component = web`,
		"gitlab": `labels=b&milestone=1`,
		"linear": `{"and":[{"labels":{"some":{"name":{"eqIgnoreCase":"a"}}}},{"labels":{"some":{"name":{"eqIgnoreCase":"b"}}}},{"priority":{"eq":1}}]}`,
	} {
		e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": {Type: typ, URL: "https://x", Token: "env:PROOFMILL_TEST_TOKEN", Path: "P"}}}}
		e.Route.From.Connection, e.Route.From.Labels, e.Route.To.Repos = "c", []string{"a", "b"}, []string{"o/r"}
		e.Route.From.Query = map[string]string{"gitlab": "milestone=1", "linear": `{"priority":{"eq":1}}`}[typ]
		if e.Route.From.Query == "" {
			e.Route.From.Query = "component = web"
		}
		p, err := newIntake(e)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := p.(*tracker).filter(); err != nil || got != want {
			t.Errorf("%s: %s %v", typ, got, err)
		}
		e.Route.From.Labels = []string{`a" OR project = "SECRET`}
		if _, err := newIntake(e); err == nil {
			t.Errorf("%s: a label changed the query", typ)
		}
	}
}
