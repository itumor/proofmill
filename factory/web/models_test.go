package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// network stands between listClient and the world for every test of this package: no test reaches a provider.
type network struct {
	mu      sync.Mutex
	server  *httptest.Server // nil: there is no network
	answers map[string]http.HandlerFunc
	calls   []string // address and credential of each request
}

var world = &network{}

func init() { listClient.Transport = world }

func (n *network) RoundTrip(r *http.Request) (*http.Response, error) {
	n.mu.Lock()
	n.calls = append(n.calls, r.Method+" "+r.URL.Scheme+"://"+r.URL.Host+r.URL.Path+" "+r.Header.Get("X-Api-Key")+r.Header.Get("Authorization"))
	server := n.server
	n.mu.Unlock()
	if server == nil {
		return nil, errors.New("a test has no network")
	}
	to, _ := url.Parse(server.URL)
	r = r.Clone(r.Context())
	r.Host, r.URL.Scheme, r.URL.Host = r.URL.Host, to.Scheme, to.Host
	return server.Client().Transport.RoundTrip(r)
}

// asked returns the requests since the last call, sorted.
func (n *network) asked() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.calls
	n.calls = nil
	slices.Sort(out)
	return out
}

func (n *network) set(host string, h http.HandlerFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answers[host] = h
}

const (
	claudeHost = "api.anthropic.com"
	ownHost    = "models.example.com"
)

// standIn answers for the providers, by the name of the host.
func standIn(t *testing.T) *network {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		world.mu.Lock()
		h := world.answers[r.Host]
		world.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	world.mu.Lock()
	world.server, world.answers, world.calls = server, map[string]http.HandlerFunc{}, nil
	world.mu.Unlock()
	t.Cleanup(func() {
		world.mu.Lock()
		world.server = nil
		world.mu.Unlock()
		server.Close()
	})
	return world
}

func says(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(text)) }
}

func listing(names ...string) http.HandlerFunc {
	data := []map[string]any{}
	for _, name := range names {
		data = append(data, map[string]any{"id": name, "object": "model"})
	}
	b, _ := json.Marshal(map[string]any{"data": data})
	return says(string(b))
}

var optgroups = regexp.MustCompile(`(?s)<optgroup label="([^"]*)">(.*?)</optgroup>`)

// listOf returns the select of role n, without its groups, and what is in each group.
func listOf(t *testing.T, page, n string) (whole string, groups map[string]string) {
	t.Helper()
	_, rest, ok := strings.Cut(page, `<select id="model`+n+`" name="model`+n+`"`)
	whole, _, end := strings.Cut(rest, "</select>")
	if !ok || !end {
		t.Fatal("no list for role", n, page)
	}
	groups = map[string]string{}
	for _, m := range optgroups.FindAllStringSubmatch(whole, -1) {
		if _, twice := groups[m[1]]; twice {
			t.Error("two groups are called", m[1])
		}
		groups[m[1]] = m[2]
	}
	return whole, groups
}

func option(name, more string) string { return `<option value="` + name + `"` + more + `>` + name }

const (
	compatible = "A server that speaks like OpenAI"
	another    = `<option value="" selected>Another name</option>`
)

func (p *panel) admin() *http.Client {
	p.t.Helper()
	c, _, _ := p.login("admin@example.com", nil, nil)
	return c
}

// write replaces the settings of the panel.
func (p *panel) write(file, text string) {
	p.t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
	p.s.reload()
	if p.s.broken {
		p.t.Fatal("the settings do not load")
	}
}

func TestModelListFromTheProvider(t *testing.T) {
	p, file := withModels(t)
	n := standIn(t)
	n.set(claudeHost, listing("big-one", "claude-new"))
	n.set(ownHost, says(`{"data":[{"id":"older","created":1},{"id":"other-one","created":2},{"id":"newest","created":3}]}`))
	admin := p.admin()
	_, form := p.get(admin, "/setup/models")
	writer, groups := listOf(t, form, "1")
	if !strings.Contains(groups["Anthropic"], option("big-one", " selected")) || !strings.Contains(groups["Anthropic"], option("claude-new", "")) ||
		!strings.Contains(groups[compatible], option("newest", "")+`</option>`+option("other-one", "")+`</option>`+option("older", "")) {
		t.Error(writer)
	}
	for _, title := range []string{"OpenAI, known prices", "Amazon Bedrock, known prices", "Google Vertex AI, known prices"} {
		if !strings.Contains(groups[title], "<option") {
			t.Error("no group", title)
		}
	}
	if strings.Count(writer, " selected") != 1 || !strings.HasSuffix(writer, `<option value="">Another name</option>`) {
		t.Error("the choices are wrong:", writer)
	}
	if reviewer, _ := listOf(t, form, "2"); !strings.Contains(reviewer, option("other-one", " selected")) {
		t.Error(reviewer)
	}
	if planner, _ := listOf(t, form, "0"); !strings.Contains(planner, another) {
		t.Error("a role without a model has one:", planner)
	}
	if !strings.Contains(form, "The list comes from api.anthropic.com.") || !strings.Contains(form, "The list comes from models.example.com.") {
		t.Error("the page does not say where the lists come from")
	}
	code, review := p.post(admin, "/setup/models", with(typed(form), "model1", "claude-new"))
	if code != 200 || !strings.Contains(review, "<td>claude-new</td>") {
		t.Fatal(code, review)
	}
	if code, page := p.post(admin, "/setup/models", with(carry(review), "step", "save")); code != 200 {
		t.Fatal(code, page)
	}
	if c, err := config.Load(file); err != nil || c.Models["writer"].Model != "claude-new" {
		t.Error(err, c.Models)
	}
}

func TestModelListAnotherName(t *testing.T) {
	p, file := withModels(t)
	standIn(t).set(claudeHost, listing("big-one"))
	admin := p.admin()
	_, form := p.get(admin, "/setup/models")
	fields := func(pairs ...string) url.Values {
		return with(with(typed(form), "model1", "", "other1", "my-own"), pairs...)
	}
	has := func(what, page string) {
		t.Helper()
		if list, _ := listOf(t, page, "1"); !strings.Contains(list, another) || !strings.Contains(page, `name="other1" value="my-own"`) {
			t.Error(what, "lost the name:", list)
		}
	}
	code, review := p.post(admin, "/setup/models", fields())
	if code != 200 || !strings.Contains(review, "<td>my-own</td>") {
		t.Fatal(code, review)
	}
	_, page := p.post(admin, "/setup/models", with(carry(review), "step", "back"))
	has("back", page)
	code, page = p.post(admin, "/setup/models", fields("kind1", "codex anthropic"))
	if code != 422 {
		t.Error("control:", code)
	}
	has("a refusal", page)
	_, page = p.post(admin, "/setup/models", fields("kind1", "", "step", "list"))
	has("the button without a program", page)
	if code, page := p.post(admin, "/setup/models", fields("other1", "")); code != 422 || !strings.Contains(page, "name of the model is missing") {
		t.Error("no name at all:", code)
	}
	// The list wins, so a name that still stands in the text field does nothing.
	if _, page := p.post(admin, "/setup/models", fields("model1", "big-one")); !strings.Contains(page, "Nothing is different") {
		t.Error("the text field won over the list:", page)
	}
	if code, page := p.post(admin, "/setup/models", with(carry(review), "step", "save")); code != 200 {
		t.Fatal(code, page)
	}
	if c, err := config.Load(file); err != nil || c.Models["writer"].Model != "my-own" {
		t.Error(err, c.Models)
	}
	_, page = p.get(admin, "/setup/models")
	has("the saved form", page)
}

func TestModelListFallback(t *testing.T) {
	if l := newLists(); l.wait != 5*time.Second {
		t.Error("a provider may take", l.wait)
	}
	known := "claude-opus-5-5"
	for name, x := range map[string]struct {
		answer http.HandlerFunc
		why    string
	}{
		"401":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, "refused the key with status 401"},
		"500":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, "status 500"},
		"slow": {func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "did not answer in time"},
		"slow body": {func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"data":[`))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, "did not answer in time"},
		"broken":      {says(`{"data":[{"id":`), "is no list of models"},
		"another":     {says(`{"data":"none"}`), "is no list of models"},
		"empty":       {says(`{"data":[]}`), "named no model"},
		"10 MB":       {says(`{"data":[{"id":"huge-one"}],"x":"` + strings.Repeat("x", 10<<20) + `"}`), "too large"},
		"no key":      {nil, "no key for Anthropic"},
		"key in file": {nil, "no key for Anthropic"},
	} {
		t.Run(name, func(t *testing.T) {
			p, file := withModels(t)
			n := standIn(t)
			n.set(claudeHost, x.answer)
			n.set(ownHost, listing("other-one"))
			if strings.HasPrefix(name, "slow") {
				p.s.lists.wait = 200 * time.Millisecond // both cases end at it, never before it
			}
			switch name {
			case "no key":
				t.Setenv("PROOFMILL_TEST_MODEL", "")
			case "key in file":
				os.WriteFile(p.dir+"/key", []byte("fake-in-a-file"), 0o600)
				p.write(file, strings.Replace(tuned1, "env:PROOFMILL_TEST_MODEL", "file:"+p.dir+"/key", 1))
			}
			code, form := p.get(p.admin(), "/setup/models")
			_, groups := listOf(t, form, "1")
			if code != 200 || !strings.Contains(groups["Anthropic, known prices"], option(known, "")) || strings.Contains(form, "huge-one") {
				t.Error(code, groups)
			}
			if !strings.Contains(form, "with a known price, because ") || !strings.Contains(form, x.why) {
				t.Error("the page does not say why:", form)
			}
			if asked := slices.ContainsFunc(n.asked(), func(s string) bool { return strings.Contains(s, claudeHost) }); asked != (x.answer != nil) {
				t.Error("asked:", asked)
			}

		})
	}
	for provider, x := range map[string][3]string{
		"bedrock": {"https://bedrock-runtime.eu-west-1.amazonaws.com", "Amazon Bedrock", "anthropic.claude-opus-5-5"},
		"vertex":  {"https://x.example.com/v1/projects/p/locations/l", "Google Vertex AI", "claude-opus-5-5@default"},
	} {
		t.Run(provider, func(t *testing.T) {
			p, file := withModels(t)
			n := standIn(t)
			p.write(file, strings.Replace(tuned1, "provider: anthropic, model: big-one,", "provider: "+provider+", model: big-one, url: '"+x[0]+"',", 1))
			_, form := p.get(p.admin(), "/setup/models")
			if _, groups := listOf(t, form, "1"); !strings.Contains(groups[x[1]+", known prices"], option(x[2], "")) || !strings.Contains(form, "Proofmill cannot ask "+x[1]) {
				t.Error(groups)
			}
			if got := n.asked(); len(got) != 1 || !strings.Contains(got[0], ownHost) {
				t.Error("asked:", got)
			}
		})
	}
	t.Run("a price of the settings", func(t *testing.T) {
		p, file := withModels(t)
		t.Setenv("PROOFMILL_TEST_MODEL", "")
		p.write(file, strings.Replace(tuned1, "model_choice: { on: true }", "model_choice: { on: true, prices: { big-one: { input: 1, output: 2 } } }", 1))
		_, form := p.get(p.admin(), "/setup/models")
		if _, groups := listOf(t, form, "1"); !strings.Contains(groups["Anthropic, known prices"], option("big-one", " selected")) {
			t.Error(groups)
		}
	})
}

func TestModelListHidesTheKey(t *testing.T) {
	p, _ := withModels(t)
	n := standIn(t)
	echo := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":"provider-text %s %s"}`, r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"))
		}
	}
	admin := p.admin()
	pages := ""
	printed := heard(t, func() {
		for _, status := range []int{200, 400, 401, 500} {
			n.set(claudeHost, echo(status))
			n.set(ownHost, echo(status))
			_, form := p.get(admin, "/setup/models")
			_, again := p.post(admin, "/setup/models", with(typed(form), "step", "list"))
			_, review := p.post(admin, "/setup/models", with(typed(form), "model1", "new-one"))
			_, saved := p.post(admin, "/setup/models", with(typed(form), "model1", ""))
			pages += form + again + review + saved
		}
	})
	if calls := strings.Join(n.asked(), "\n"); !strings.Contains(calls, "fake-value-1") || !strings.Contains(calls, "Bearer fake-value-2") {
		t.Error("control: the providers did not get the keys:", calls)
	}
	log, _ := os.ReadFile(audit.File(p.dir))
	kept := ""
	for key, a := range p.s.lists.kept {
		kept += fmt.Sprintln(key, a.err)
	}
	for where, text := range map[string]string{"a page": pages, "the output": printed, "the log": string(log), "an error": kept} {
		if strings.Contains(text, "fake-") || strings.Contains(text, "provider-text") {
			t.Errorf("%s shows a key or the text of the provider: %s", where, text)
		}
	}
	if !strings.Contains(kept, "status 401") && !strings.Contains(kept, "status 500") {
		t.Error("control: no error was kept:", kept)
	}
}

func TestModelListCallsOnlyTheSavedAddress(t *testing.T) {
	p, file := withModels(t)
	n := standIn(t)
	t.Setenv("PROOFMILL_TEST_NEW", "fake-"+"value-3")
	home, own := "GET https://"+claudeHost+"/v1/models fake-value-1", "GET https://"+ownHost+"/v1/models Bearer fake-value-2"
	n.set(claudeHost, listing("big-one"))
	n.set(ownHost, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example.net/v1/models", http.StatusTemporaryRedirect)
	})
	admin := p.admin()
	_, form := p.get(admin, "/setup/models")
	if got := n.asked(); !slices.Equal(got, []string{home, own}) {
		t.Error("the form asked", got)
	}
	if !strings.Contains(form, "status 307") {
		t.Error("the page does not say why:", form)
	}
	elsewhere := []string{"url1", "https://elsewhere.example.net", "key1", "PROOFMILL_TEST_NEW", "url2", "https://elsewhere.example.net/v1", "key2", "PROOFMILL_TEST_NEW"}
	for _, step := range []string{"list", "check", "back"} {
		p.post(admin, "/setup/models", with(with(typed(form), elsewhere...), "step", step))
		want := []string{}
		if step == "list" {
			want = []string{home, own}
		}
		if got := n.asked(); !slices.Equal(got, want) {
			t.Error(step, "asked", got)
		}
	}
	// Two roles with one server are one question, and an address of the settings wins over the usual one.
	n.set(ownHost, listing("big-one", "other-one"))

	p.write(file, strings.Replace(strings.Replace(tuned1, "model: big-one,", "model: big-one, url: 'https://gateway.example.com/claude',", 1), "models:\n",
		"models:\n  planner: { harness: claude-code, provider: anthropic, model: big-two, url: 'https://gateway.example.com/claude', key: \"env:PROOFMILL_TEST_MODEL\" }\n", 1))
	n.asked()
	p.post(admin, "/setup/models", with(typed(form), "step", "list"))
	if got := n.asked(); !slices.Equal(got, []string{"GET https://gateway.example.com/claude/v1/models fake-value-1", own}) {
		t.Error("asked", got)
	}
}

func TestModelListIsKeptAnHour(t *testing.T) {
	p, _ := withModels(t)
	n := standIn(t)
	n.set(claudeHost, listing("big-one", "first-answer"))
	n.set(ownHost, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	now := time.Now()
	p.s.lists.now = func() time.Time { return now }
	admin := p.admin()
	asks := func(when string, want ...string) string {
		t.Helper()
		_, form := p.get(admin, "/setup/models")
		var hosts []string
		for _, call := range n.asked() {
			u, _ := url.Parse(strings.Fields(call)[1])
			hosts = append(hosts, u.Host)
		}
		if !slices.Equal(hosts, want) {
			t.Errorf("%s: asked %v, want %v", when, hosts, want)
		}
		return form
	}
	asks("at first", claudeHost, ownHost)
	n.set(claudeHost, listing("big-one", "second-answer"))
	now = now.Add(59 * time.Second)
	asks("at once again")
	now = now.Add(2 * time.Second)
	asks("a failure after a minute", ownHost)
	now = now.Add(58 * time.Minute)
	form := asks("after 59 minutes", ownHost)
	if !strings.Contains(form, "first-answer") {
		t.Error("the list was not kept")
	}
	now = now.Add(time.Minute)
	if form = asks("after an hour", claudeHost, ownHost); !strings.Contains(form, "second-answer") {
		t.Error("the list is old")
	}
	n.set(claudeHost, listing("big-one", "third-answer"))
	code, page := p.post(admin, "/setup/models", with(typed(form), "model1", "third-answer", "url2", "https://typed.example.com/v1", "key2", "PROOFMILL_TYPED", "effort1", "high", "step", "list"))
	if got := n.asked(); code != 200 || len(got) != 2 {
		t.Error("the button asked", got, code)
	}
	for _, want := range []string{option("third-answer", " selected"), `value="https://typed.example.com/v1"`, `value="PROOFMILL_TYPED"`, `<option value="high" selected>`} {
		if !strings.Contains(page, want) {
			t.Error("the button lost", want)
		}
	}
	if p.count("config.changed") != 0 {
		t.Error("the button changed the settings")
	}
	viewer, _, _ := p.login("vera@example.com", nil, nil)
	if code, _ := p.post(viewer, "/setup/models", url.Values{"step": {"list"}}); code != 403 || len(n.asked()) != 0 {
		t.Error("a viewer can ask the providers:", code)
	}
}

func TestModelListWithoutAPrice(t *testing.T) {
	p, _ := withModels(t)
	n := standIn(t)
	n.set(claudeHost, listing("claude-opus-5-5", "brand-new"))
	n.set(ownHost, listing("other-one"))
	admin := p.admin()
	_, form := p.get(admin, "/setup/models")
	list, _ := listOf(t, form, "1")
	if !strings.Contains(list, `<option value="brand-new">brand-new, no known price</option>`) || !strings.Contains(list, `<option value="claude-opus-5-5">claude-opus-5-5</option>`) {
		t.Error(list)
	}
	if own, _ := listOf(t, form, "2"); !strings.Contains(own, `<option value="other-one" selected>other-one</option>`) || strings.Contains(form, "The price of other-one") {
		t.Error("a server of one's own needs a price:", own)
	}
	if !strings.Contains(form, "The price of big-one is not known.") {
		t.Error("the page does not say that the model needs a price")
	}
	for name, unknown := range map[string]bool{"brand-new": true, "claude-opus-5-5": false} {
		if _, page := p.post(admin, "/setup/models", with(typed(form), "model1", name, "step", "list")); strings.Contains(page, "The price of "+name+" is not known.") != unknown {
			t.Error(name, page)
		}
		if code, review := p.post(admin, "/setup/models", with(typed(form), "model1", name)); code != 200 || !strings.Contains(review, "<td>"+name+"</td>") {
			t.Error("nobody can choose", name, code)
		}
	}
}

func TestModelListEfforts(t *testing.T) {
	p, _ := withModels(t)
	yes, no := map[string]bool{"supported": true}, map[string]bool{"supported": false}
	one := func(id string, effort any) map[string]any {
		return map[string]any{"id": id, "capabilities": map[string]any{"effort": effort}}
	}
	b, _ := json.Marshal(map[string]any{"data": []any{
		one("some", map[string]any{"supported": true, "low": yes, "high": yes, "medium": no, "xhigh": nil, "strange": yes}),
		one("none", map[string]any{"supported": false, "low": no}),
		one("odd", "yes"), one("null", nil), map[string]any{"id": "silent"},
	}})
	n := standIn(t)
	n.set(claudeHost, says(string(b)))
	admin := p.admin()
	_, form := p.get(admin, "/setup/models")
	levels := func(page string) (out []string) {
		_, rest, _ := strings.Cut(page, `<select id="effort1"`)
		rest, _, _ = strings.Cut(rest, "</select>")
		for _, m := range regexp.MustCompile(`<option value="([^"]+)"`).FindAllStringSubmatch(rest, -1) {
			out = append(out, m[1])
		}
		return out
	}
	all := []string{"low", "medium", "high", "xhigh", "max", "ultra"}
	for name, want := range map[string][]string{"some": {"low", "high"}, "none": nil, "odd": all, "null": all, "silent": all, "big-one": all} {
		if _, page := p.post(admin, "/setup/models", with(typed(form), "model1", name, "step", "list")); !slices.Equal(levels(page), want) {
			t.Errorf("%s: %v, want %v", name, levels(page), want)
		}
	}
	for level, warned := range map[string]bool{"medium": true, "high": false} {
		code, review := p.post(admin, "/setup/models", with(typed(form), "model1", "some", "effort1", level))
		if code != 200 || strings.Contains(review, "does not name "+level+" as a level of some") != warned {
			t.Error(level, code, review)
		}
		// What somebody chose does not go away without a word.
		if _, page := p.post(admin, "/setup/models", with(carry(review), "step", "back")); !strings.Contains(page, `<option value="`+level+`" selected>`) {
			t.Error("back lost", level)
		}
	}
}

func TestModelListOfAWay(t *testing.T) {
	p, file := withModels(t)
	n := standIn(t)
	n.set(ownHost, listing("other-one"))
	config.Built["model_choice"] = []string{"builtin", "plan"}
	var offers func(context.Context, ports.Env) ([]ports.Offer, error)
	ports.Describe("plan", ports.Way{Title: "With a plan", Offers: func(ctx context.Context, e ports.Env) ([]ports.Offer, error) {
		if e.Name != "plan" || e.Config == nil || e.Settings["on"] != true {
			t.Error("the way got", e.Name, e.Settings)
		}
		return offers(ctx, e)
	}})
	t.Cleanup(func() { ports.Describe("plan", ports.Way{Title: "With a plan"}) })
	p.write(file, strings.Replace(tuned1, "model_choice: { on: true }", "model_choice: { on: true, roles: { writer: plan } }", 1))
	admin := p.admin()

	offers = func(context.Context, ports.Env) ([]ports.Offer, error) {
		return []ports.Offer{{Name: "big-one", Efforts: []string{"low"}}, {Name: "of-the-plan"}}, nil
	}
	_, form := p.get(admin, "/setup/models")
	list, groups := listOf(t, form, "1")
	if len(groups) != 1 || groups["With a plan"] != option("big-one", " selected")+"</option>"+option("of-the-plan", "")+"</option>" || !strings.Contains(form, "The list comes from With a plan.") {
		t.Error(list)
	}
	if !strings.Contains(form, `<select id="effort1" name="effort1" aria-describedby="h-effort1"><option value="">Default of the model</option><option value="low">low</option></select>`) {
		t.Error("the levels of the way are not used")
	}
	if got := n.asked(); len(got) != 1 || !strings.Contains(got[0], ownHost) {
		t.Error("asked", got)
	}
	if code, review := p.post(admin, "/setup/models", with(typed(form), "model1", "of-the-plan")); code != 200 || !strings.Contains(review, "<td>of-the-plan</td>") {
		t.Error(code, review)
	}

	hang := make(chan struct{})
	defer close(hang)
	for name, f := range map[string]func(context.Context, ports.Env) ([]ports.Offer, error){
		"error": func(context.Context, ports.Env) ([]ports.Offer, error) { return nil, errors.New("way-secret") },
		"panic": func(context.Context, ports.Env) ([]ports.Offer, error) { panic("way-secret") },
		"empty": func(context.Context, ports.Env) ([]ports.Offer, error) { return nil, nil },
		"hangs": func(context.Context, ports.Env) ([]ports.Offer, error) { <-hang; return nil, nil },
	} {
		offers = f
		if name == "hangs" {
			p.s.lists.wait = 200 * time.Millisecond
		}
		code, page := p.post(admin, "/setup/models", with(typed(form), "step", "list"))
		p.s.lists.wait = 5 * time.Second
		_, groups := listOf(t, page, "1")
		if code != 200 || !strings.Contains(groups["Anthropic, known prices"], option("claude-opus-5-5", "")) || !strings.Contains(page, "because this way did not") || strings.Contains(page, "way-secret") {
			t.Error(name, code, page)
		}
	}
}

func TestModelListLimitsNames(t *testing.T) {
	p, _ := withModels(t)
	n := standIn(t)
	long, fits := strings.Repeat("é", 201), strings.Repeat("é", 200)
	names := []string{"<script>alert(1)</script>", `"><b>x`, "turn\u202earound", long, fits, "", " ", "twice", "twice"}
	for i := range 300 {
		names = append(names, fmt.Sprintf("model-%03d", i))
	}
	n.set(claudeHost, listing(names...))
	_, form := p.get(p.admin(), "/setup/models")
	_, groups := listOf(t, form, "1")
	got := groups["Anthropic"]
	if strings.Contains(own(form), "<script") || strings.Contains(form, "<b>x") || !strings.Contains(got, html.EscapeString("<script>alert(1)</script>")) {
		t.Error("a name is not plain text:", got)
	}
	if strings.Contains(got, ">turn\u202earound") || !strings.Contains(got, ">turn\uFFFDaround") {
		t.Error("a name turns the text around it")
	}
	if count := strings.Count(got, "<option"); count != 200 || strings.Contains(got, long) || !strings.Contains(got, fits) || strings.Count(got, `value="twice"`) != 1 {
		t.Error("names:", count)
	}
}
