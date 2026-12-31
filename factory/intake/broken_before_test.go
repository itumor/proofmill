package intake

import (
	"fmt"
	"strings"
	"testing"
)

// skips writes a finished job whose check failed without its change too.
func (o *own) skips(tests string, jobs ...string) {
	o.Helper()
	for _, job := range jobs {
		for _, r := range []struct {
			action string
			detail any
		}{
			{"gate.start", map[string]bool{"allow": true}},
			{"plan", map[string]any{"plan": map[string]any{"changes": []any{map[string]any{"repo": "acme/shop"}}}}},
			{"round", map[string]any{"repo": "acme/shop", "evidence": []any{map[string]any{"name": "go: go test", "result": "skipped", "log": "FOREIGN log"}},
				"failed_before": []any{map[string]any{"check": "go: go test", "tests": tests}}}},
			{"job.opened", nil},
		} {
			if _, err := o.log.Append("a", r.action, job, r.detail); err != nil {
				o.Fatal(err)
			}
		}
	}
}

func TestDetectBrokenBeforeOnce(t *testing.T) {
	const tests = "TestLogin\nTestShop/with_a_`tick`\n@team"
	for _, typ := range []string{"github", "gitlab", "gitea"} {
		o := newOwn(t, typ, entry)
		o.skips(tests, "acme-shop-1")
		o.wants(0, 0, "no ticket for project Shop")
		o.skips(tests, "acme-shop-2")
		o.wants(0, 1, "https://x/1")
		text := fmt.Sprint(o.f.posts[0]["title"], "\n", o.f.posts[0]["body"], o.f.posts[0]["description"])
		for _, want := range []string{"the check go: go test already fails without a change", "- acme-shop-1\n- acme-shop-2\n", "- TestLogin\n", "- TestShop/with_a_?tick?\n"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: no %q in %s", typ, want, text)
			}
		}
		if strings.Contains(text, "`") || strings.Contains(text, "@") || strings.Contains(text, "FOREIGN") {
			t.Errorf("%s: %s", typ, text)
		}
		if p, err := planInText(text); p != nil || err != nil {
			t.Error("it holds a plan")
		}
		o.skips(tests, "acme-shop-3")
		o.wants(2, 1, "no ticket for project Shop") // the ticket told the first two
		o.skips("TestOther", "acme-shop-4")
		o.wants(2, 1, "still open: https://x/1") // other tests, and still the same cause
	}
	// Another cause still needs three jobs.
	o := newOwn(t, "github", entry)
	o.stops(refusedLine, "acme-shop-1", "acme-shop-2")
	o.wants(0, 0, "no ticket for project Shop")
}
