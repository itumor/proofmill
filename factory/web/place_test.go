package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

func TestTheJobPageNamesTheFileAndTheLine(t *testing.T) {
	p := newPanel(t)
	record := func(action, job string, detail any) error {
		_, err := p.s.log.Append("x", action, job, detail)
		return err
	}
	add := func(action string, detail any) {
		t.Helper()
		if err := record(action, "J-1", detail); err != nil {
			t.Fatal(err)
		}
	}
	add("gate.start", ports.Decision{Allow: true})
	add("plan", map[string]any{"plan": contract.Plan{RiskClass: "code", Changes: []contract.Change{{Repo: "a/b"}}}})
	diff := "diff --git a/factory/x.go b/factory/x.go\n--- a/factory/x.go\n+++ b/factory/x.go\n@@ -11 +11,2 @@\n a\n+\tos.Remove(\"value-of-a-password\")\n"
	reason, err := autonomy.Open(record, "r", "", "code", "auto", []string{"data_deletion"}, ports.Opened{Job: "J-1", Repo: "a/b", Request: ports.Request{ID: "1"}}, []byte(diff), nil)
	if err != nil {
		t.Fatal(err)
	}
	add("gate.merge", ports.Decision{Reason: reason})
	add("job.opened", map[string]any{"result": map[string]any{"requests": []string{"https://forge.example/a/b/pull/1"}}})

	c, _, _ := p.login("vera@example.com", nil, nil)
	code, page := p.get(c, "/job?key=J-1")
	page, _, ok := strings.Cut(page, "<h2>Records</h2>") // they show every detail anyway
	const want = `class &#34;data_deletion&#34; always needs a person: factory/x.go line 12`
	if code != 200 || !ok || !strings.Contains(page, `tabindex="0">`+want+`</span>`) || !strings.Contains(page, `<dt>Next step</dt><dd>Read the request, and merge or close it, because `+want+`.</dd>`) {
		t.Errorf("%d, no file and line in:\n%s", code, page)
	}
	if strings.Contains(page, "value-of-a-password") {
		t.Error("the page shows the text of the line")
	}
}
