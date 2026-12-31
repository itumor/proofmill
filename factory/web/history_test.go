package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/results"
)

// setupWith returns the setup page of a factory with two repos and these records.
func setupWith(t *testing.T, add func(func(action string, detail any))) string {
	t.Helper()
	p := newPanel(t)
	r := config.Route{Name: "Shop"}
	r.To.Repos = []string{"a/app", "a/web"}
	p.s.config().Routes = []config.Route{r}
	log, err := audit.Open(audit.File(p.dir))
	if err != nil {
		t.Fatal(err)
	}
	add(func(action string, detail any) {
		t.Helper()
		if _, err := log.Append("a", action, "", detail); err != nil {
			t.Fatal(err)
		}
	})
	browser, _, _ := p.login("vera@example.com", nil, nil)
	_, page := p.get(browser, "/setup")
	return page
}

func TestPanelShowsHistoryFindings(t *testing.T) {
	const title = "Secrets in the history"
	if page := setupWith(t, func(func(string, any)) {}); !strings.Contains(page, "How this factory is set up") || strings.Contains(page, title) {
		t.Error("a factory without a scan")
	}
	page := setupWith(t, func(add func(string, any)) {
		add(results.HistoryScanned, results.NewHistory("a/app", "1", []results.OldSecret{{Rule: "a-rule", File: "<i>old", Commit: "0123456789abcdef"}}))
		add(results.HistoryFailed, results.History{Repo: "a/web", Where: "2", Reason: "the image is <b>missing"})
	})
	for _, want := range []string{title, "a/app: 1 found", "<td>a-rule</td><td>&lt;i&gt;old</td><td>0123456789abcdef</td>", "a/web: not scanned yet.", "the image is &lt;b&gt;missing"} {
		if strings.Count(page, want) != 1 {
			t.Errorf("%q is there %d times", want, strings.Count(page, want))
		}
	}
}

// Even a record that holds more than it should, because somebody else wrote it, shows only the place.
func TestHistoryPageShowsNoValue(t *testing.T) {
	planted := "madeup" + "-" + strings.Repeat("c4", 12)
	page := setupWith(t, func(add func(string, any)) {
		add(results.HistoryScanned, map[string]any{"repo": "a/app", "where": "1", "count": 1, "secret": planted,
			"findings": []any{map[string]any{"rule": "a-rule", "file": "old", "commit": "0123", "secret": planted, "match": planted}}})
	})
	if !strings.Contains(page, "<td>a-rule</td>") || strings.Contains(page, planted) {
		t.Error("the page shows the value, or not the finding")
	}
}
