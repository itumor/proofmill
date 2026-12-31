package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
)

func TestCheckNamesAPackWithoutTests(t *testing.T) {
	p, _ := withFile(t)
	var problems, notes []string
	p.s.doctor = func(context.Context, command.Env, int) []string { return problems }
	p.s.notes = func(_ context.Context, e command.Env, n int) []string {
		if n != 0 || e.Data != p.dir {
			t.Error("the notes are about another project:", n, e.Data)
		}
		return notes
	}
	c, _, _ := p.login("otto@example.com", nil, nil)
	check := func() string {
		t.Helper()
		code, page := p.post(c, "/setup/check", url.Values{"n": {"0"}})
		if code != 200 {
			t.Error(code, page)
		}
		return page
	}
	if page := check(); strings.Contains(page, "Good to know") {
		t.Error("a note about nothing:", page)
	}
	const note = "Route 1: the pack go finds no test on the main branch of shop/web &lt;b&gt;."
	notes = []string{strings.NewReplacer("&lt;", "<", "&gt;", ">").Replace(note)}
	if page := check(); !strings.Contains(page, "<li>"+note+"</li>") || !strings.Contains(page, "No problems found.") {
		t.Error("beside a healthy project:", page)
	}
	problems = []string{"Route 1 cannot write to shop/web."}
	if page := check(); !strings.Contains(page, "<li>"+note+"</li>") || !strings.Contains(page, "cannot write") || strings.Contains(page, "No problems found") {
		t.Error("beside a problem:", page)
	}
}
