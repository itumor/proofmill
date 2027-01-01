package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/internal/waittest"
)

func TestAConflictThatWaitsForYou(t *testing.T) {
	const words, button = "waits for you, with a merge conflict", `action="/again"`
	p := newPanel(t)
	r := config.Route{ResolveConflicts: true, WaitWithConflicts: true}
	r.To.Repos = []string{"a/b"}
	p.s.config().Routes = []config.Route{r}
	add := p.finished(one)
	add("request.state", afterwards.Followed{Repo: "a/b", URL: one, State: "open", Conflict: true})
	vera, _, _ := p.login("vera@example.com", nil, nil)
	otto, _, _ := p.login("otto@example.com", nil, nil)
	if _, page := p.get(otto, "/job?key=J-1"); strings.Contains(page, words) || strings.Contains(page, button) {
		t.Error("control: nothing is noted yet")
	}
	if code, _ := p.post(otto, "/again", url.Values{"job": {"J-1"}}); code != 409 || p.count("conflict.asked") != 0 || len(p.started) != 0 {
		t.Error("a start without a noted conflict:", code)
	}
	note := router.Conflict{Repo: "a/b", URL: one, Head: "h1", Base: "b1", Files: []string{"docs/architecture.md", "web/<b>.go"}}
	add("conflict.waits", note)

	_, page := p.get(otto, "/job?key=J-1")
	for _, want := range []string{words, "docs/architecture.md", "web/&lt;b&gt;.go", button} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of the job has no %q: %s", want, page)
		}
	}
	if _, page := p.get(otto, "/"); !strings.Contains(page, words+" in docs/architecture.md, web/&lt;b&gt;.go") {
		t.Error("the list of what needs a person:", page)
	}
	if _, page := p.get(vera, "/job?key=J-1"); !strings.Contains(page, words) || strings.Contains(page, button) {
		t.Error("a viewer sees the button, or does not see the state")
	}
	if code, _ := p.post(vera, "/again", url.Values{"job": {"J-1"}}); code != 403 || p.count("conflict.asked") != 0 {
		t.Error("a viewer started the job:", code)
	}

	log, err := audit.Open(audit.File(p.dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := control.Halt(log, p.dir, "x", false); err != nil {
		t.Fatal(err)
	}
	if code, _ := p.post(otto, "/again", url.Values{"job": {"J-1"}}); code != 409 || p.count("conflict.asked") != 0 || control.Stopped(p.dir) == nil {
		t.Error("the button started a stopped factory:", code)
	}
	if err := control.Release(log, p.dir, "x"); err != nil {
		t.Fatal(err)
	}

	if code, page := p.post(otto, "/again", url.Values{"job": {"J-1"}}); code != 200 || strings.Contains(page, button) || !strings.Contains(page, "otto@example.com asked the factory to solve it") {
		t.Errorf("%d %s", code, page)
	}
	if who := waittest.Receive(t, p.started, "the run"); who != "otto@example.com operator" {
		t.Error(who)
	}
	if code, _ := p.post(otto, "/again", url.Values{"job": {"J-1"}}); code != 409 || p.count("conflict.asked") != 1 {
		t.Error("the second click is a decision too:", code)
	}

	// A factory that keeps running takes it up by itself.
	note.Base = "b2"
	add("conflict.waits", note)
	k, err := control.Keep(p.dir, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if code, _ := p.post(otto, "/again", url.Values{"job": {"J-1"}}); code != 200 || p.count("conflict.asked") != 2 || len(p.started) != 0 {
		t.Error("with a running factory:", code)
	}
}
