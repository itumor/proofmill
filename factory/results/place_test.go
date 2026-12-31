package results

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
)

const because = `class "data_deletion" always needs a person: factory/x.go line 12`

// said is the answer of the gates with this reason.
func said(reason string) string {
	b, _ := json.Marshal(map[string]string{"reason": reason})
	return "gate.merge " + string(b)
}

func TestResultsNameTheFileAndTheLine(t *testing.T) {
	now := begin.Add(2 * time.Hour)
	report := func(recs []audit.Record) string {
		var b bytes.Buffer
		Sum(Of(recs, cfg, now), now, 30, "").Text(&b)
		return b.String()
	}
	const title = "\nWaits for a person because of its class\n"
	line := "  a-app-1 " + url + ": " + because + "\n"
	record := `autonomy.opened {"level":"propose","repo":"a/app","id":"1"}`
	before := []string{start, plan, allowed, written, passed}
	with := func(more ...string) []string { return append(before[:len(before):len(before)], more...) }
	for name, lines := range map[string][]string{
		"with a record":         with(record, said(because), opened),
		"without a record":      with(said(because), opened),
		"after an older reason": with(said(`class "secrets" always needs a person: old.go`), opened, `publish.resume {}`, said(because), opened),
		"asked again":           with(record, said(because), opened, start, opened),
	} {
		j := one(t, cfg, now, lines...)
		if len(j.ByClass) != 1 || j.ByClass[0] != (ByClass{url, because}) || !strings.Contains(j.Next, because+".") || j.Outcome != Waiting {
			t.Errorf("%s: %s %+v, next %q", name, j.Outcome, j.ByClass, j.Next)
		}
		if got := report(tape("a-app-1", lines...)); !strings.Contains(got, title+line) {
			t.Errorf("%s:\n%s", name, got)
		}
		b, err := json.Marshal(j)
		if want, _ := json.Marshal(because); err != nil || !strings.Contains(string(b), `"by_class":[{"request":"`+url+`","reason":`+string(want)+`}]`) {
			t.Errorf("%s: %v %s", name, err, b)
		}
	}
	for name, lines := range map[string][]string{
		"an older log":  with(record, said(`class "data_deletion" always needs a person`), opened),
		"another level": with(said("level propose: a person merges"), opened),
		"merged":        with(record, said(because), opened, merged),
	} {
		if j := one(t, cfg, now, lines...); len(j.ByClass) != 0 || strings.Contains(j.Next, "class") {
			t.Errorf("%s: %+v, next %q", name, j.ByClass, j.Next)
		}
		if got := report(tape("a-app-1", lines...)); strings.Contains(got, title) {
			t.Errorf("%s:\n%s", name, got)
		}
	}

	// Of two requests only the open one with a protected class is named, with or without a record.
	two := `job.opened {"result":{"requests":["` + url + `","https://forge.example/a/lib/pull/7"]}}`
	other := said(strings.Replace(because, "x.go", "y.go", 1))
	for name, lines := range map[string][]string{
		"with records":    with(record, said(because), `autonomy.opened {"level":"propose","repo":"a/lib","id":"7"}`, other, two, merged),
		"without records": with(said(because), other, two, merged),
	} {
		j := one(t, cfg, now, lines...)
		if len(j.ByClass) != 1 || j.ByClass[0].Request != "https://forge.example/a/lib/pull/7" || !strings.Contains(j.ByClass[0].Reason, "y.go") {
			t.Errorf("two requests, %s: %+v", name, j.ByClass)
		}
	}

	// The name of a file is text of others, and the list is short.
	if j := one(t, cfg, now, with(said(because+"\u202e\u001b[2J"), opened)...); strings.ContainsAny(j.Next+j.ByClass[0].Reason, "\u202e\u001b") {
		t.Errorf("%q", j.Next)
	}
	var many []audit.Record
	for i := range Shown + 2 {
		many = append(many, tape(fmt.Sprintf("a-app-%d", i+1), with(said(because), opened)...)...)
	}
	if got := report(many); strings.Count(got, because) != Shown || !strings.Contains(got, "  and 2 more, see proofmill results --json\n") {
		t.Errorf("a long list:\n%s", got)
	}
}
