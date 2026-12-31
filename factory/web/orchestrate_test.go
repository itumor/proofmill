package web

import (
	"strings"
	"testing"
)

func TestOrchestrateFirstPageNamesTheOtherTicket(t *testing.T) {
	p := newPanel(t)
	add := func(action string, detail any) {
		t.Helper()
		if _, err := p.s.log.Append("x", action, "J-2", detail); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(reason string) {
		add("job.waiting", map[string]any{"result": map[string]string{"state": "waiting", "reason": reason}})
	}
	add("gate.start", map[string]bool{"allow": true})
	add("plan", map[string]any{"plan": map[string]any{"scope": "the second one", "changes": []any{map[string]any{"repo": "a/b", "files": []string{"page.html"}}}}})
	wait("waits for J-1: both change <b>page.html (orchestrate)")
	c, _, _ := p.login("vera@example.com", nil, nil)
	const why = `<span class="why">waits for J-1: both change &lt;b&gt;page.html (orchestrate)</span>`
	_, page := p.get(c, "/")
	for _, want := range []string{why, "<b>waiting</b> at Build", "No recent job needs a person."} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in %s", want, page)
		}
	}
	for _, not := range []string{"Waits for a person", "Waiting for a person"} {
		if strings.Contains(page, not) {
			t.Errorf("%q is in %s", not, page)
		}
	}
	if _, page = p.get(c, "/job?key=J-2"); strings.Contains(page, "Review pending plans") || !strings.Contains(page, "waits for J-1") {
		t.Error("the page of the job:", page)
	}

	add("gate.start", map[string]bool{"allow": true})
	add("replan", map[string]any{"outdated": true, "cause": "the merge of J-1 changed page.html"})
	if _, page = p.get(c, "/"); !strings.Contains(page, "New plan, because the old one is out of date: the merge of J-1 changed page.html") {
		t.Error(page)
	}

	wait("waits for J-1: label after:J-1, which failed, and only its merge ends this, so a person has to look (orchestrate)")
	if _, page = p.get(c, "/"); !strings.Contains(page, "1 job needs a person.") || !strings.Contains(page, "waits for J-1: label after:J-1, which failed") {
		t.Error("nobody is told:", page)
	}
}
