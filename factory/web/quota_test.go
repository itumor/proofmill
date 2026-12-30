package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/quota"
)

func TestLimitsOfTheProviders(t *testing.T) {
	p := newPanel(t)
	c, _, first := p.login("vera@example.com", nil, nil)
	if _, cost := p.get(c, "/cost"); strings.Count(cost, "not reported") != 2 || strings.Contains(first, "All limits") {
		t.Errorf("without a report: %s", cost)
	}
	now := time.Now()
	for _, l := range []quota.Limit{
		{Provider: quota.Claude, Window: quota.FiveHours, Used: new(0.85), Reset: now.Add(time.Hour), Seen: now.Add(-3 * time.Minute)},
		{Provider: quota.Claude, Window: quota.Week, Used: new(0.99), Reset: now.Add(-time.Hour), Seen: now.Add(-50 * time.Hour)},
		{Provider: "<script>x", Window: "<b>day", Used: new(0.9), Reset: now.Add(time.Hour)},
		{Provider: "anthropic/m", Window: "tokens", Key: true, Used: new(0.95), Reset: now.Add(time.Minute)},
	} {
		if err := quota.Save(p.dir, l); err != nil {
			t.Fatal(err)
		}
	}
	_, cost := p.get(c, "/cost")
	for _, want := range []string{"Claude, 5 hours", "85&nbsp;%", "3 minutes ago", "99&nbsp;% before it started again", "2 days ago", "&lt;script&gt;x, &lt;b&gt;day", "API keys", "anthropic/m, tokens"} {
		if !strings.Contains(cost, want) {
			t.Errorf("no %q on the page Cost", want)
		}
	}
	if strings.Count(cost, "not reported") != 1 || strings.Contains(cost, "<script>x") {
		t.Error("Codex reported nothing, and names are text")
	}
	_, first = p.get(c, "/")
	for want, there := range map[string]bool{"Claude: 85 % of the limit for 5 hours": true, "All limits": true, "99 %": false, "95 %": false, "<script>x": false} {
		if strings.Contains(first, want) != there {
			t.Errorf("%q on the first page: %v", want, !there)
		}
	}
	os.RemoveAll(filepath.Join(p.dir, "quota"))
	os.WriteFile(filepath.Join(p.dir, "quota"), nil, 0o600)
	if code, cost := p.get(c, "/cost"); code != 200 || !strings.Contains(cost, "cannot be read now") || strings.Contains(cost, "not reported") {
		t.Errorf("limits that cannot be read: %d", code)
	}
}
