package results

import (
	"testing"
	"time"
)

func TestAPartIsPartlyDone(t *testing.T) {
	const part = `plan {"plan":{"changes":[{"repo":"a/app"}],"remaining":"the second step"}}`
	revert := `request.state {"repo":"a/app","url":"https://forge.example/a/app/pull/2","state":"merged","reverts":true}`
	now := begin.Add(2 * time.Hour)
	for name, c := range map[string]struct {
		lines []string
		want  string
		says  Outcome
	}{
		"merged":               {[]string{start, part, allowed, written, passed, opened, merged}, "the second step", Unchecked},
		"told":                 {[]string{start, part, allowed, written, passed, opened, merged, "ticket.parted"}, "the second step", Unchecked},
		"good":                 {[]string{start, part, allowed, written, passed, opened, merged, `after.healthy {"repo":"a/app"}`}, "the second step", Good},
		"the whole ticket":     {[]string{start, plan, allowed, written, passed, opened, merged}, "", Unchecked},
		"not merged":           {[]string{start, part, allowed, written, passed, opened}, "", Waiting},
		"taken back":           {[]string{start, part, allowed, written, passed, opened, merged, revert}, "", Reverted},
		"a person took it":     {[]string{start, part, allowed, written, passed, opened, merged, "ticket.kept"}, "", Unchecked},
		"a newer plan does it": {[]string{start, part, start, plan, allowed, written, passed, opened, merged}, "", Unchecked},
	} {
		j := one(t, cfg, now, c.lines...)
		if j.Remaining != c.want || j.Outcome != c.says {
			t.Errorf("%s: %q %s", name, j.Remaining, j.Outcome)
		}
		if n := len(Parts([]*Job{j}, now, Recent)); (n == 1) != (c.want != "") {
			t.Errorf("%s: listed %d times", name, n)
		}
		if n := len(Parts([]*Job{j}, now.Add(2*Recent), Recent)); n != 0 {
			t.Errorf("%s: an old one is listed", name)
		}
	}
}
