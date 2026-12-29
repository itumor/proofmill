package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/ports"
)

const (
	one = "https://git.example.com/a/b/pulls/1"
	two = "https://git.example.com/a/c/pulls/2"
)

// finished is a job that opened these requests.
func (p *panel) finished(urls ...string) func(action string, detail any) {
	add := func(action string, detail any) {
		p.t.Helper()
		if _, err := p.s.log.Append("x", action, "J-1", detail); err != nil {
			p.t.Fatal(err)
		}
	}
	add("gate.start", ports.Decision{Allow: true})
	add("job.opened", map[string]any{"result": map[string]any{"requests": urls}})
	return add
}

func (p *panel) asked(list map[string]afterwards.Asked) {
	b, _ := json.Marshal(list)
	if err := os.WriteFile(filepath.Join(p.dir, "asked.json"), b, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// Each state of a request, in the words of the page.
func TestTheStateOfARequestIsShown(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for want, f := range map[string]afterwards.Followed{
		"Open.":                          {State: "open", CI: "none"},
		"Open, checks running.":          {State: "open", CI: "pending"},
		"Open, checks passed.":           {State: "open", CI: "passed"},
		"Open, checks failed.":           {State: "open", CI: "failed"},
		"Open, checks passed, approved.": {State: "open", CI: "passed", Approved: 1},
		"Open, checks passed, conflict with the target branch.": {State: "open", CI: "passed", Conflict: true},
		"Merged 2026-12-01 10:00 UTC by ann.":                   {State: "merged", MergedAt: at, MergedBy: "ann"},
		"Merged 2026-12-01 10:00 UTC.":                          {State: "merged", MergedAt: at},
		"Merged.":                                               {State: "merged"},
		"Closed without a merge.":                               {State: "closed"},
	} {
		p := newPanel(t)
		add := p.finished(one)
		f.URL = one
		add("request.state", f)
		p.asked(map[string]afterwards.Asked{one: {At: time.Now().Add(-4*time.Minute - time.Second)}})
		c, _, _ := p.login("vera@example.com", nil, nil)
		if _, page := p.get(c, "/job?key=J-1"); !strings.Contains(page, "<b>"+want+"</b>") || !strings.Contains(page, `href="`+one+`"`) || !strings.Contains(page, "Asked 4 minutes ago.") || strings.Contains(page, "No new answer") {
			t.Errorf("want %q: %s", want, page)
		}
	}
}

// Without an answer the page says so, and still shows what was known before.
func TestAForgeThatDoesNotAnswer(t *testing.T) {
	p := newPanel(t)
	add := p.finished(one, two)
	c, _, _ := p.login("vera@example.com", nil, nil)
	if _, page := p.get(c, "/job?key=J-1"); strings.Count(page, "The forge was not asked yet") != 2 {
		t.Error(page)
	}
	add("request.state", afterwards.Followed{URL: one, State: "open", CI: "passed"})
	p.asked(map[string]afterwards.Asked{one: {At: time.Now().Add(-49 * time.Hour), Problem: `secret env:X is empty <b>x`}, two: {Problem: "secret env:X is empty"}, "J-1": {Problem: "403 from the tracker"}})
	_, page := p.get(c, "/job?key=J-1")
	for _, want := range []string{"Open, checks passed.", "Asked 2 days ago.", "No new answer: secret env:X is empty &lt;b&gt;x", "The forge was not asked yet", "No new answer: 403 from the tracker"} {
		if !strings.Contains(page, want) {
			t.Errorf("%q is missing: %s", want, page)
		}
	}
}

func TestTheTicketAfterTheMerge(t *testing.T) {
	for action, want := range map[string]string{
		"ticket.closed": "closed, because every request is merged, <time",
		"ticket.opened": "open again, because the change was taken back, <time",
		"ticket.kept":   "left as it is: somebody &lt;b&gt;, <time",
		"ticket.failed": "The factory tries again: somebody &lt;b&gt;, <time",
	} {
		p := newPanel(t)
		add := p.finished(one)
		detail := map[string]any{"url": "https://t/1"}
		if strings.Contains(want, "somebody") {
			detail["reason"] = "somebody <b>"
		}
		add(action, detail)
		c, _, _ := p.login("vera@example.com", nil, nil)
		if _, page := p.get(c, "/job?key=J-1"); !strings.Contains(page, want) {
			t.Errorf("%s: %s", action, page)
		}
	}
}

func TestCheckNow(t *testing.T) {
	p := newPanel(t)
	add := p.finished(one)
	var got []afterwards.Options
	var answer error
	p.s.look = func(_ context.Context, _ command.Env, o afterwards.Options) error {
		got = append(got, o)
		return answer
	}
	form := url.Values{"job": {"J-1"}}
	viewer, _, _ := p.login("vera@example.com", nil, nil)
	operator, _, _ := p.login("otto@example.com", nil, nil)
	if _, page := p.get(viewer, "/job?key=J-1"); strings.Contains(page, `action="/check"`) {
		t.Error("a viewer sees the button")
	}
	if _, page := p.get(operator, "/job?key=J-1"); !strings.Contains(page, `action="/check"`) {
		t.Error("an operator sees no button")
	}
	if code, _ := p.post(viewer, "/check", form); code != 403 {
		t.Error("viewer:", code)
	}
	if code, _ := p.post(operator, "/check", form, "Origin", "https://evil.example.com"); code != 403 {
		t.Error("foreign origin:", code)
	}
	if code, _ := p.get(operator, "/check"); code != 405 {
		t.Error("GET:", code)
	}
	if len(got) != 0 {
		t.Fatal("a refused request asked the forge")
	}
	// Control: from the panel itself it works, for this job, and it never merges.
	if code, page := p.post(operator, "/check", form); code != 200 || !strings.Contains(page, "<h1>Job J-1</h1>") || len(got) != 1 || got[0].Job != "J-1" || got[0].Merge {
		t.Error(code, got, page)
	}
	answer = errors.New("the forge is down") // the page of the job says that
	if code, _ := p.post(operator, "/check", form); code != 200 {
		t.Error(code)
	}
	answer = afterwards.ErrBusy
	if code, page := p.post(operator, "/check", form); code != 503 || !strings.Contains(page, "asks about the requests already") {
		t.Error(code, page)
	}
	add("request.state", afterwards.Followed{URL: one, State: "merged"})
	if _, page := p.get(operator, "/job?key=J-1"); strings.Contains(page, `action="/check"`) {
		t.Error("there is nothing left to ask")
	}
}

// Visitors do not cause questions. Only the loop of the panel and the button do.
func TestAVisitAsksNobody(t *testing.T) {
	p := newPanel(t)
	p.finished(one)
	asked := make(chan afterwards.Options, 9)
	p.s.look = func(_ context.Context, _ command.Env, o afterwards.Options) error { asked <- o; return nil }
	c, _, _ := p.login("vera@example.com", nil, nil)
	for range 3 {
		p.get(c, "/")
		p.get(c, "/job?key=J-1")
	}
	if len(asked) != 0 {
		t.Error("a visit asked the forge")
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { p.s.background(ctx, time.Hour); close(over) }()
	if o := <-asked; o.Job != "" || !o.Merge || o.Age < time.Minute {
		t.Errorf("%+v", o)
	}
	stop()
	<-over
}

// The age on an open page grows, and a failed question shows, without a new record in the log.
func TestTheTagOfAJobKnowsTheAnswers(t *testing.T) {
	p := newPanel(t)
	p.finished(one)
	c, _, _ := p.login("vera@example.com", nil, nil)
	tag := func(path string) string {
		resp, err := c.Get(p.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.Header.Get("ETag")
	}
	job, queue := tag("/job?key=J-1"), tag("/")
	p.asked(map[string]afterwards.Asked{one: {Problem: "down"}})
	if tag("/job?key=J-1") == job {
		t.Error("the page of the job hides the news")
	}
	if tag("/") != queue {
		t.Error("control: the list does not show it, so it stays")
	}
}
