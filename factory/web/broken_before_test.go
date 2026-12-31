package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
)

func TestFirstPageBrokenBefore(t *testing.T) {
	p := newPanel(t)
	r := config.Route{Name: "<b>Shop"}
	r.To.Repos = []string{"a/app"}
	c := p.s.config()
	c.Routes = []config.Route{r}
	log, err := audit.Open(audit.File(p.dir))
	if err != nil {
		t.Fatal(err)
	}
	job := func(key, result string, before ...any) {
		t.Helper()
		for _, x := range []struct {
			action string
			detail any
		}{
			{"gate.start", map[string]bool{"allow": true}},
			{"plan", map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "a/app"}}}}},
			{"round", map[string]any{"repo": "a/app", "evidence": []any{map[string]any{"name": "go: <i>test", "result": result}}, "failed_before": before}},
			{"job.opened", nil},
		} {
			if _, err := log.Append("a", x.action, key, x.detail); err != nil {
				t.Fatal(err)
			}
		}
	}
	const says = "fails without a change"
	broken := map[string]any{"check": "go: <i>test", "tests": "TestA"}
	job("a-app-1", "skipped", broken)
	browser, _, first := p.login("vera@example.com", nil, nil)
	if strings.Contains(first, says) {
		t.Error("one job is enough")
	}
	job("a-app-2", "skipped", broken)
	recs, err := log.Records()
	if err != nil {
		t.Fatal(err)
	}
	_, first = p.get(browser, "/")
	for _, want := range []string{"&lt;b&gt;Shop: the check go: &lt;i&gt;test " + says, "since <time", when(recs[2].At), "Nothing merges alone until it passes."} {
		if !strings.Contains(first, want) {
			t.Errorf("no %q on the first page", want)
		}
	}
	if strings.Count(first, says) != 1 || strings.Contains(first, "<i>test") {
		t.Error("it is one line, and names are text")
	}
	job("a-app-3", "passed")
	if _, first = p.get(browser, "/"); strings.Contains(first, says) {
		t.Error("the check passed, and the line is still there")
	}
}
