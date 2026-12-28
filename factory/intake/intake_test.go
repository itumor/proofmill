package intake

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
	"github.com/sortie-ai/sortie/internal/domain"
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
	if p, err := planInText("{code}\n" + planLines + "# a comment\n  expected_result: ok{code}\n\n- a list"); err != nil || p.ExpectedResult != "ok" {
		t.Errorf("a comment or the end of a block changed the plan: %+v %v", p, err)
	}
	if p, err := planInText("{noformat}\n" + planLines + "  expected_result: ok {noformat}\nBye."); err != nil || p.ExpectedResult != "ok" {
		t.Errorf("the end of a block is in the plan: %+v %v", p, err)
	}
	for name, text := range map[string]string{"two plans": planLines + "x\n" + planLines, "unknown field": planLines + "  risk_clas: code\n", "empty": "proofmill-plan:\n",
		"second with a comment": planLines + "x\nproofmill-plan: # newer\n  scope: t\n", "second in one line": planLines + "x\nproofmill-plan: {scope: t}", "second in quotes": planLines + "x\n\"proofmill-plan\":\n  scope: t\n",
		"in one line": "proofmill-plan: {scope: t}", "indented": "  " + strings.ReplaceAll(planLines, "\n", "\n  "), "a tab": planLines + "\texpected_result: ok\n",
		"a field after a blank line": planLines + "\nacceptance_checks:\n  - {name: a, command: b}\n", "a wide space": planLines + "\u00a0\u00a0expected_result: ok\n",
		"second in a block": planLines + "{code}\n{code:yaml}proofmill-plan:\n  scope: t\n{code}", "a field at the left": planLines + "expected_result: ok\n", "a list at the left": planLines + "  acceptance_checks:\n- name: a\n  command: b\n"} {
		if p, err := planInText(text); err == nil {
			t.Errorf("%s was accepted: %+v", name, p)
		}
	}
}

func TestKeysDoNotMeet(t *testing.T) {
	seen := map[string]string{}
	long := strings.Repeat("group/", 12)
	for _, project := range []string{"acme/app", "acme/web", long + "a", "x" + long + "a", "acme/web_app", "acme/web.app", "acme/web-app", "acme-web/app", "acme/web/app"} {
		tr := &tracker{conn: config.Connection{Type: "gitlab"}, project: project}
		k, err := tr.key("7")
		if err != nil || seen[k] != "" {
			t.Errorf("%s: key %q, also of %q: %v", project, k, seen[k], err)
		}
		seen[k] = project
	}
	if k, _ := (&tracker{conn: config.Connection{Type: "gitlab"}, project: "acme/app"}).key("7"); k != "acme-app-7" {
		t.Error("a simple name stays readable:", k)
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

func post(h http.Handler, method, body, signature string) int {
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	if signature != "" {
		r.Header.Set("X-Hub-Signature-256", signature)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func sign(key, body string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookTakesOnlySignedTickets(t *testing.T) {
	const key, good = "0123456789abcdef", `{"title":"x","author":"bot"}`
	h := receiver{t.TempDir(), []byte(key)}
	big := `{"title":"x","author":"bot","body":"` + strings.Repeat("x", 1<<20) + `"}`
	for _, c := range []struct {
		name, method, body, signature string
		want                          int
	}{
		{"no signature", "POST", good, "", 401}, {"another key", "POST", good, sign("x", good), 401}, {"another body", "POST", good, sign(key, good+" "), 401},
		{"no POST", "PUT", good, sign(key, good), 405}, {"too large", "POST", big, sign(key, big), 413},
	} {
		if got := post(h, c.method, c.body, c.signature); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if list, _ := os.ReadDir(h.dir); len(list) != 0 {
		t.Error("a refused request left a file:", list)
	}
	for _, bad := range []string{`{"key":"../x","title":"x","author":"bot"}`, `{"title":"x","author":"bot","schedule":{}}`, `{"title":"x"}`, `{"author":"x"}`,
		`{"title":"x","author":"bot","files":[]}`, good + good, "{\"title\":\"x\xff\",\"author\":\"bot\"}", `{"title":"x","author":"bot","key":"` + strings.Repeat("k", 60) + `"}`} {
		if got := post(h, "POST", bad, sign(key, bad)); got != 400 {
			t.Errorf("%s: %d", bad, got)
		}
	}
	if got := post(receiver{filepath.Join(h.dir, "missing"), h.key}, "POST", good, sign(key, good)); got != 500 {
		t.Error("the sender must learn that it can try again:", got)
	}
	for i, want := range []int{201, 200} {
		if got := post(h, "POST", good, sign(key, good)); got != want {
			t.Error("control: delivery", i+1, got)
		}
	}
}

func fileRoute(dir string, labels ...string) (ports.Env, *[]string) {
	var refused []string
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": {Type: "file", Path: dir}}},
		Record: func(kind, job string, _ any) error { refused = append(refused, kind+" "+job); return nil }}
	e.Route.From.Connection, e.Route.From.Labels, e.Route.To.Repos = "c", labels, []string{"o/first", "o/second"}
	return e, &refused
}

// What a bot sends arrives unchanged, whatever its JSON library escapes.
func TestWebhookKeepsTheText(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tickets [prod]") // the name is no pattern
	os.Mkdir(dir, 0o700)
	h := receiver{dir: dir}
	for i, text := range []string{"\tgo test ./...\nfails", "\n", "a\u007fb\u0085c\u2028d", "😀 <b>&", "- x: [", "#!/bin/sh"} {
		b, _ := json.Marshal(map[string]any{"key": fmt.Sprint(i), "title": "t", "author": "ann", "body": text, "plan": map[string]any{"files": []string{"a"}, "risk_class": "code"}})
		if created, err := h.store(b); !created {
			t.Errorf("%q: %v", text, err)
		}
	}
	if created, err := h.store([]byte(`{"key":"esc","title":"a\/b \ud83d\ude00","author":"ann"}`)); !created {
		t.Error(err)
	}
	e, refused := fileRoute(dir)
	p, err := newIntake(e)
	if err != nil || len(*refused) > 0 {
		t.Fatal(err, *refused)
	}
	got := p.(*files).tickets
	if len(got) != 7 || got["webhook_0"].Body != "\tgo test ./...\nfails" || got["webhook_1"].Body != "\n" || got["webhook_2"].Body != "a\u007fb\u0085c\u2028d" ||
		got["webhook_0"].Plan.RiskClass != "code" || got["webhook_esc"].Title != "a/b 😀" {
		t.Errorf("%+v", got)
	}
	if got["webhook_0"].Author != "webhook:ann" {
		t.Error("a bot can pose as a person")
	}
}

// A key from a webhook can never be the key of a ticket from elsewhere, whichever comes first.
func TestWebhookCannotTakeAnotherKey(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"KAN-1", "T-1", "CRON-20260305-0000"} {
		if _, err := (receiver{dir: dir}).store([]byte(`{"key":"` + key + `","title":"x","author":"bot"}`)); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "zz.yaml"), []byte("{key: T-1, title: a, author: ann}"), 0o600)
	e, refused := fileRoute(dir)
	p, err := newIntake(e)
	if err != nil || len(*refused) > 0 {
		t.Fatal(err, *refused)
	}
	for key, tk := range p.(*files).tickets {
		if strings.HasPrefix(key, "webhook_") != strings.HasPrefix(tk.Author, "webhook:") {
			t.Error(key, tk.Author)
		}
	}
	if p.(*files).tickets["T-1"].Author != "ann" {
		t.Error("the ticket of a person is gone")
	}
}

func TestWebhookSettings(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_GOOD", "0123456789abcdef")
	t.Setenv("PROOFMILL_TEST_SHORT", "0123456789abcde")
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // a receiver that starts ends at once
	run := func(on bool, connection, secret string) error {
		c := &config.Config{Connections: map[string]config.Connection{"files": {Type: "file", Path: t.TempDir()}, "jira": {Type: "jira"}},
			Features: map[string]config.Feature{"intake": {On: on}}}
		return serve(ctx, command.Env{Config: c}, []string{"--listen", "127.0.0.1:0", "--connection", connection, "--secret", "env:" + secret})
	}
	for name, err := range map[string]error{"off": run(false, "files", "PROOFMILL_TEST_GOOD"), "not a folder": run(true, "jira", "PROOFMILL_TEST_GOOD"),
		"unknown": run(true, "x", "PROOFMILL_TEST_GOOD"), "short secret": run(true, "files", "PROOFMILL_TEST_SHORT"), "no secret": run(true, "files", "PROOFMILL_TEST_NONE")} {
		if err == nil {
			t.Error(name, "was accepted")
		}
	}
	if err := run(true, "files", "PROOFMILL_TEST_GOOD"); err != nil {
		t.Error("control:", err)
	}
}

// One bad file leaves a trace and does not stop the others.
func TestTicketFiles(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"a.yaml": "{key: A, title: a, author: ann, labels: [x, y], plan: {files: [f]}}", "b.yaml": "{key: A, title: twice, author: ann, labels: [x]}",
		"c.yaml": "{key: C, title: c, labels: [x]}", "d.yaml": "{key: D, author: ann, labels: [x]}", "e.yaml": "{key: ../e, title: e, author: ann}",
		"l.yaml": "key: L\ntitle: l\nauthor: ann\n---\nkey: M\ntitle: m\nauthor: ann\n",
		"f.yaml": "{key: F, title: f, author: ann, oops: 1}", "g.yaml": "{key: G, title: g, author: ann, labels: [y]}", "h.yaml": "{key: H, title: h, author: ann, labels: [x]}",
		"i.yaml": "{key: I, title: i, author: ann, schedule: {every: 30s}}", "j.yaml": "{key: J, title: j, author: ann, schedule: {every: 1h, at: 1h}}",
		"k.yaml": "{key: " + strings.Repeat("k", 60) + ", title: k, author: ann, schedule: {every: 1h}}", "notes.txt": "x", ".hidden.yaml": "x",
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
	}
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(dir, "k.yaml"), old, old)
	e, refused := fileRoute(dir, "x")
	p, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	got := p.(*files).tickets
	if len(got) != 2 || got["A"].Title != "a" || got["H"].Title != "h" {
		t.Errorf("%+v", got)
	}
	slices.Sort(*refused)
	var want []string
	for _, f := range strings.Split("bcdefijkl", "") {
		want = append(want, "ticket.refused "+f+".yaml")
	}
	if !slices.Equal(*refused, want) {
		t.Errorf("refused %v, want %v", *refused, want)
	}
	if _, plan, err := p.Ticket(t.Context(), domain.Issue{Identifier: "A"}); err != nil || plan.Changes[0].Repo != "o/first" {
		t.Error("files belong to the first repo:", plan, err)
	}
	e, _ = fileRoute(filepath.Join(dir, "a.yaml"))
	if _, err := newIntake(e); err == nil {
		t.Error("a folder that cannot be read looks like no tickets")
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
	if err := trustCA(file, s.URL); err != nil {
		t.Fatal(err)
	}
	if err := get(); err != nil {
		t.Error(err)
	}
	// The same authority vouches for no other address.
	s = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("{}")) }))
	defer s.Close()
	if get() == nil {
		t.Error("the authority of one server is trusted for another one")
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
		e.Settings = map[string]any{"statuses": map[string]any{"typo": map[string]any{"todo": "x"}}}
		if _, err := newIntake(e); err == nil {
			t.Errorf("%s: statuses of an unknown connection were ignored", typ)
		}
		e.Settings = nil
		for _, bad := range []string{"a,b", "a\nb", `a\`} {
			e.Route.From.Labels = []string{bad}
			if _, err := newIntake(e); err == nil {
				t.Errorf("%s: label %q was accepted", typ, bad)
			}
		}
		e.Route.From.Labels = []string{`a" OR project = "SECRET`}
		if _, err := newIntake(e); err == nil {
			t.Errorf("%s: a label changed the query", typ)
		}
	}
}

// Two servers can both have a ticket KAN-1, which would be one branch.
func TestSameProjectOnTwoServers(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	conn := func(url string) config.Connection {
		return config.Connection{Type: "jira", URL: url, Path: "KAN", Token: "env:PROOFMILL_TEST_TOKEN"}
	}
	var a, b config.Route
	a.From.Connection, a.To.Connection, a.To.Repos = "a", "out", []string{"o/r"}
	b.From.Connection, b.To.Connection, b.To.Repos = "b", "out", []string{"o/other", "o/r"}
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"a": conn("https://a"), "b": conn("https://b")}, Routes: []config.Route{a, b}}, Route: a}
	if _, err := newIntake(e); err == nil {
		t.Error("two tickets can share a branch")
	}
	// Tickets and code in one project need no path. Its name counts all the same.
	own := e
	own.Config = &config.Config{Connections: map[string]config.Connection{"out": {Type: "gitlab", URL: "https://a", Token: "env:PROOFMILL_TEST_TOKEN"},
		"b": {Type: "github", URL: "https://b", Path: "o/r", Token: "env:PROOFMILL_TEST_TOKEN"}}, Routes: []config.Route{b, b}}
	own.Config.Routes[0].From.Connection, own.Config.Routes[0].To.Repos = "out", []string{"o/r"}
	for _, r := range own.Config.Routes {
		if own.Route = r; r.From.Connection == "b" {
			own.Route.To.Repos = []string{"o/r"}
		}
		if _, err := newIntake(own); err == nil {
			t.Error("two tickets can share a branch, seen from", r.From.Connection)
		}
	}
	// The audit log, the approvals and undo know a job by its key, so other repos do not help.
	e.Config.Routes[1].To.Repos = []string{"o/other"}
	if _, err := newIntake(e); err == nil {
		t.Error("two tickets can share a name")
	}
	e.Config.Connections["b"] = conn("https://a/") // the same tickets with another token
	if _, err := newIntake(e); err != nil {
		t.Error("control:", err)
	}
}

func TestTrackerSettingsAreChecked(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	try := func(typ, project, query string, statuses map[string]any) error {
		e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": {Type: typ, URL: "https://x", Path: project, Token: "env:PROOFMILL_TEST_TOKEN"}}},
			Settings: map[string]any{"statuses": map[string]any{"c": statuses}}}
		e.Route.From.Connection, e.Route.From.Labels, e.Route.From.Query, e.Route.To.Repos = "c", []string{"a", "b"}, query, []string{"o/r"}
		p, err := newIntake(e)
		if err == nil {
			_, err = p.(*tracker).filter()
		}
		return err
	}
	for name, err := range map[string]error{"project": try("jira", `K" OR project = "S`, "", nil), "two lists of labels": try("gitlab", "g/p", "labels=x", nil),
		"unknown status": try("jira", "K", "", map[string]any{"doing": "x"}), "status without a name": try("jira", "K", "", map[string]any{"todo": ""})} {
		if err == nil {
			t.Error(name, "was accepted")
		}
	}
	if err := try("jira", "K", "", map[string]any{"todo": "Open"}); err != nil {
		t.Error("control:", err)
	}
	if _, err := (&planText{Files: []string{"a"}, Changes: []contract.Change{{Repo: "o/r"}}}).plan([]string{"o/r"}); err == nil {
		t.Error("files and changes together were accepted")
	}
}

// The person counts before the bot that acted for them, and the token follows no redirect.
func TestAuthor(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer other.Close()
	answer := func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":{"issue":{"creator":{"email":"ann@example.com"},"botActor":{"name":"bot"}}}}`))
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w, r) }))
	defer s.Close()
	tr := &tracker{conn: config.Connection{Type: "linear"}, endpoint: s.URL, token: "x"}
	if a, err := tr.author(t.Context(), domain.Issue{ID: "1"}); err != nil || a != "ann@example.com" {
		t.Error(a, err)
	}
	answer = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }
	if _, err := tr.author(t.Context(), domain.Issue{ID: "1"}); err == nil || hit {
		t.Error("the redirect was followed", err)
	}
}

func TestStatusesOfAConnection(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	e := ports.Env{Config: &config.Config{Connections: map[string]config.Connection{"c": {Type: "jira", URL: "https://x", Path: "K",
		Token: "env:PROOFMILL_TEST_TOKEN", Statuses: map[string]string{"todo": "Open", "review": "Check"}}}},
		Settings: map[string]any{"statuses": map[string]any{"c": map[string]any{"review": "Look"}}}}
	e.Route.From.Connection, e.Route.To.Repos = "c", []string{"o/r"}
	p, err := newIntake(e)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.(*tracker).status; s["todo"] != "Open" || s["review"] != "Look" || s["done"] != "Done" {
		t.Error(s)
	}
}
