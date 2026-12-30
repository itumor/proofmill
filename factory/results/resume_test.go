package results

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAResumedJobShowsItsStep(t *testing.T) {
	const resume = `resume {"step":"build","tries":1}`
	now := begin.Add(time.Hour)
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"goes on":              {[]string{start, plan, allowed, start, resume, allowed}, "Build"},
		"and gets its request": {[]string{start, plan, allowed, start, resume, allowed, passed, opened}, "Build"},
		"never killed":         {[]string{start, plan, allowed, passed, opened}, ""},
		"a new run":            {[]string{start, plan, allowed, start, resume, `job.failed {}`, start}, ""},
		"an unknown step":      {[]string{start, `resume {"step":"dance"}`}, ""},
	} {
		j := one(t, cfg, now, c.lines...)
		b, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), `"resumed":"`+c.want+`"`); j.Resumed != c.want || got != (c.want != "") {
			t.Errorf("%s: %s", name, b)
		}
		var text strings.Builder
		Sum([]*Job{j}, now, 30, "").Text(&text)
		shown := false
		for l := range strings.Lines(text.String()) {
			shown = shown || strings.Contains(l, "a-app-1") && strings.Contains(l, "resumed at Build")
		}
		if shown != (c.want != "") {
			t.Errorf("%s: %s", name, text.String())
		}
	}
}
