package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

const hostile = `<img src=x onerror=alert(1)>` + "\u202e"

// broke is a panel with one job whose merge broke the target branch, and with hostile text in each field.
func broke(t *testing.T) (*panel, func(string, any)) {
	p := newPanel(t)
	p.s.env.Config.Features["after_merge"] = config.Feature{On: true}
	add := p.finished(one)
	add("request.state", afterwards.Followed{Repo: "a/b", URL: one, State: "merged", MergedAt: time.Now().Add(-time.Hour)})
	add("after.broken", afterwards.Seen{Repo: "a/b", Commit: "c", Reason: "checks failed " + hostile, Link: "https://ci.example.com/1", Log: "log " + hostile, Before: "passed"})
	return p, add
}

// Everybody who may read sees the results, and text of others stays text.
func TestTheResultsPage(t *testing.T) {
	p, _ := broke(t)
	p.s.log.Append("x", "gate.start", "J-2", ports.Decision{Allow: true})
	p.s.log.Append("x", "job.failed", "J-2", map[string]any{"result": map[string]any{"reason": "the worker ended with exit code 137 " + hostile}})
	for _, who := range []string{"vera", "otto", "anna", "admin"} {
		c, _, _ := p.login(who+"@example.com", nil, nil)
		code, page := p.get(c, "/results?days=7")
		if code != 200 || strings.Contains(own(page), "<script") || strings.Contains(page, "<img") {
			t.Fatal(who, code, page)
		}
		for _, want := range []string{"Results of the last 7 days", "no proof that a change is right", "1 of 2", "merged and broke something", "At Plan: the system killed the worker", `href="/job?key=J-2"`, "A percentage appears from 20 tickets on"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: %q is missing: %s", who, want, page)
			}
		}
		if strings.Contains(page, " %") {
			t.Error("a percentage of two tickets")
		}
	}
	stranger, _, _ := p.login("rita@example.com", nil, nil)
	if code, page := p.get(stranger, "/results"); code != 403 || strings.Contains(page, "J-2") {
		t.Error("no role:", code)
	}
	c, _, _ := p.login("vera@example.com", nil, nil)
	for _, q := range []string{"?days=0", "?days=-1", "?days=x", "?project=" + url.QueryEscape(hostile), "?days=90&project=nobody"} {
		if code, page := p.get(c, "/results"+q); code != 200 || strings.Contains(page, "<img") || !strings.Contains(page, "of 2") {
			t.Error(q, code, page)
		}
	}
}

// The first page names what needs a person, with one next step for each, and at most a few.
func TestTheFirstPageSaysWhatNeedsAPerson(t *testing.T) {
	p, _ := broke(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	_, page := p.get(c, "/")
	for _, want := range []string{"What needs a person now", "merged and broke something.", "Look at the failed checks.", `href="https://ci.example.com/1"`} {
		if !strings.Contains(page, want) {
			t.Errorf("%q is missing: %s", want, page)
		}
	}
	for _, k := range []string{"K-1", "K-2", "K-3", "K-4", "K-5", "K-6"} {
		p.s.log.Append("x", "gate.start", k, ports.Decision{Allow: true})
		p.s.log.Append("x", "job.failed", k, map[string]any{"result": map[string]any{"reason": "EOF"}})
	}
	if _, page = p.get(c, "/"); strings.Count(page, `class="next"`) != needed || !strings.Contains(page, "And 2 more.") {
		t.Error(page)
	}
	if _, page = p.get(c, "/?show=stopped"); strings.Contains(page, "What needs a person now") {
		t.Error("a filtered list repeats it")
	}
	if _, page = p.get(c, "/?show=done"); !strings.Contains(page, `title="Broken after merge"`) {
		t.Error("the row of a broken merge looks fine under a filter:", page)
	}
}

func TestTheJobAfterTheMerge(t *testing.T) {
	for state, c := range map[string]struct {
		seen *afterwards.Seen
		want string
	}{
		"waiting":   {nil, "Waiting.</b>"},
		"healthy":   {&afterwards.Seen{Repo: "a/b"}, "Good, the checks passed.</b>"},
		"unclear":   {&afterwards.Seen{Repo: "a/b", Commit: "c", Before: "failed", Reason: "before too"}, "Not known.</b>"},
		"unchecked": {&afterwards.Seen{Repo: "a/b", Reason: "no checks"}, "Not checked.</b>"},
	} {
		p := newPanel(t)
		p.s.env.Config.Features["after_merge"] = config.Feature{On: true}
		add := p.finished(one)
		add("request.state", afterwards.Followed{Repo: "a/b", URL: one, State: "merged", MergedAt: time.Now().Add(-time.Hour)})
		if c.seen != nil {
			add("after."+state, *c.seen)
		}
		admin, _, _ := p.login("admin@example.com", nil, nil)
		if _, page := p.get(admin, "/job?key=J-1"); !strings.Contains(page, c.want) || strings.Contains(page, `action="/undo"`) {
			t.Errorf("%s: %s", state, page)
		}
	}
}

// The button drafts a revert for the right role only, only from the panel, and only when there is something to take back.
func TestDraftARevert(t *testing.T) {
	p, add := broke(t)
	var got []command.Env
	var answer error
	p.s.undo = func(_ context.Context, e command.Env, job string, practised bool) ([]afterwards.Reverted, error) {
		if job != "J-1" || practised {
			t.Error(job, practised)
		}
		got = append(got, e)
		return nil, answer
	}
	form := url.Values{"job": {"J-1"}}
	operator, _, _ := p.login("otto@example.com", nil, nil)
	for _, who := range []string{"vera", "anna"} { // a viewer and an approver
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if _, page := p.get(c, "/job?key=J-1"); strings.Contains(page, `action="/undo"`) || !strings.Contains(page, "Broken.</b>") {
			t.Error(who, "sees the button, or not the result")
		}
		if code, _ := p.post(c, "/undo", form); code != 403 {
			t.Error(who, code)
		}
	}
	for _, header := range [][]string{{"Origin", "https://evil.example.com"}, {"Sec-Fetch-Site", "cross-site"}, {"X-None", "1"}} {
		if code, _ := p.post(operator, "/undo", form, header...); code != 403 {
			t.Error(header, code)
		}
	}
	if code, _ := p.get(operator, "/undo?job=J-1"); code != 405 {
		t.Error("GET:", code)
	}
	if code, _ := p.post(operator, "/undo", url.Values{"job": {"J-9"}}); code != 409 {
		t.Error("no such job:", code)
	}
	if len(got) != 0 {
		t.Fatal("a refused request drafted a revert")
	}
	_, page := p.get(operator, "/job?key=J-1")
	for _, want := range []string{`action="/undo"`, "End of the log", "The checks of the commit before the merge: passed.", "&lt;img"} {
		if !strings.Contains(page, want) {
			t.Errorf("%q is missing: %s", want, page)
		}
	}
	if strings.Contains(page, "<img") || strings.Contains(page, "\u202e") {
		t.Error("text of a check reached the page as it is")
	}
	if code, _ := p.post(operator, "/undo", form); code != 200 || len(got) != 1 || got[0].Actor != "otto@example.com" || got[0].Role != "operator" {
		t.Error("control:", code, got)
	}
	answer = errors.New("no " + hostile + " key AKIA" + "ABCDEFGHIJKLMNOP")
	if code, page := p.post(operator, "/undo", form); code != 502 || strings.Contains(page, "<img") || strings.Contains(page, "AKIA") {
		t.Error(code, page)
	}
	p.s.undoing.Lock() // somebody else is at it
	if code, _ := p.post(operator, "/undo", form); code != 409 {
		t.Error("twice:", code)
	}
	p.s.undoing.Unlock()
	add("revert", map[string]any{"reverts": []afterwards.Reverted{{Repo: "a/b", URL: two}}})
	if _, page := p.get(operator, "/job?key=J-1"); strings.Contains(page, `action="/undo"`) {
		t.Error("a draft is open, and the button is still there")
	}
	if code, _ := p.post(operator, "/undo", form); code != 409 || len(got) != 2 {
		t.Error("a second draft:", code, len(got))
	}
}
