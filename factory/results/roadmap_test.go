package results

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
)

// titled is the plan record of a ticket with this title, as JSON text.
func titled(title string) string {
	return `plan {"plan":{"changes":[{"repo":"a/app"}]},"ticket":{"key":"x","title":"` + title + `"}}`
}

func TestRoadmapSections(t *testing.T) {
	const second = "https://forge.example/a/app/pull/2"
	healthy, broken := `after.healthy {"repo":"a/app"}`, `after.broken {"repo":"a/app","reason":"test failed"}`
	recs := slices.Concat(
		tape("a-app-1", start, titled("Waits for approval"), `approval.wanted {}`),
		tape("a-app-2", start, titled("Open request"), opened),
		tape("a-app-3", start, titled("At work"), allowed, written),
		tape("a-app-4", start),
		tape("a-app-5", start, titled("Good"), opened, merged, healthy),
		tape("a-app-6", start, titled("Not checked"), opened, merged),
		tape("a-app-7", start, titled("Broke"), opened, merged, broken),
		tape("a-app-8", start, plan, opened, merged),
		tape("a-app-9", start, titled("Half merged"), `job.opened {"result":{"requests":["`+url+`","`+second+`"]}}`, merged),
		tape("a-app-10", start, titled("Reverted"), opened, merged, `autonomy.revert {}`),
		tape("a-app-11", start, titled("Closed"), opened, `request.state {"url":"`+url+`","state":"closed"}`),
		tape("a-app-12", start, titled("Stopped"), `job.failed {"result":{"reason":"EOF"}}`),
		tape("a-app-13", start, titled("Old log"), opened, `autonomy.outcome {"repo":"a/app","id":"1","merged":true}`),
		tape("a-app-14", start, titled("Planned twice"), plan),
	)
	now := begin.Add(2 * time.Hour)
	want := map[string][]string{
		"## Next":        {"- **a-app-1** Waits for approval", "- **a-app-2** Open request", "- **a-app-9** Half merged <" + url + ">"},
		"## In progress": {"- **a-app-3** At work", "- **a-app-4**", "- **a-app-14** Planned twice"},
		"## Shipped": {"- **a-app-5** Good <" + url + ">", "- **a-app-6** Not checked <" + url + ">", "- **a-app-7** Broke <" + url + ">",
			"- **a-app-8** <" + url + ">", "- **a-app-13** Old log <" + url + ">"},
	}
	text := Roadmap(Of(recs, cfg, now), now, 30)
	var heads []string
	got := map[string][]string{}
	for l := range strings.Lines(text) {
		switch l = strings.TrimSuffix(l, "\n"); {
		case strings.HasPrefix(l, "#"):
			heads = append(heads, l)
		case l != "":
			h := heads[len(heads)-1]
			got[h] = append(got[h], l)
		}
	}
	if !slices.Equal(heads, []string{"## Next", "## In progress", "## Shipped"}) {
		t.Errorf("headings %q", heads)
	}
	for h, lines := range want {
		slices.Sort(lines)
		slices.Sort(got[h])
		if !slices.Equal(got[h], lines) {
			t.Errorf("%s\n got %q\nwant %q", h, got[h], lines)
		}
	}
	if strings.Contains(text, "2027") {
		t.Errorf("a date in %q", text)
	}
}

func TestRoadmapDays(t *testing.T) {
	const empty = "## Next\n\n## In progress\n\n## Shipped\n"
	if got := Roadmap(nil, begin, 30); got != empty {
		t.Errorf("without a job: %q", got)
	}
	now := begin.Add(10 * 24 * time.Hour)
	jobs := Of(tape("a-app-1", start, plan, opened), cfg, now)
	if got := Roadmap(jobs, now, 9); got != empty {
		t.Errorf("a job from before these days: %q", got)
	}
	if got := Roadmap(jobs, now, 11); !strings.Contains(got, "a-app-1") {
		t.Errorf("no job of these days: %q", got)
	}
}

func TestRoadmapHostileText(t *testing.T) {
	recs := tape("a_b", start, titled(`x\n## Shipped\u001b[2J\u202e <img src=x> [a](http://evil) *b* `+"`c`"),
		`job.opened {"result":{"requests":["javascript:alert(1)","https://f.example/1> [x](y)"]}}`,
		`request.state {"url":"javascript:alert(1)","state":"merged"}`, `request.state {"url":"https://f.example/1> [x](y)","state":"merged"}`)
	got := Roadmap(Of(recs, cfg, begin), begin, 30)
	want := "## Next\n\n## In progress\n\n## Shipped\n\n" +
		`- **a\_b** x` + "\uFFFD" + `\#\# Shipped` + "\uFFFD" + `\[2J` + "\uFFFD" + ` \<img src=x\> \[a\](http://evil) \*b\* ` + "\\`c\\`" +
		` javascript:alert(1) https://f.example/1\> \[x\](y)` + "\n"
	if got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

func TestRoadmapCommand(t *testing.T) {
	dir := t.TempDir()
	call := func(name string, args ...string) error {
		return command.All[name].Run(t.Context(), command.Env{Config: cfg, Data: dir}, args)
	}
	got, want := call("roadmap"), call("results")
	if got == nil || want == nil || got.Error() != want.Error() || !strings.Contains(got.Error(), "there is no audit log here") {
		t.Errorf("without a log: %v, and results says %v", got, want)
	}
	for _, args := range [][]string{{"--days", "0"}, {"--days", "3651"}, {"more"}} {
		if err := call("roadmap", args...); err == nil || err.Error() == got.Error() {
			t.Errorf("%q: %v", args, err)
		}
	}
	if recs, err := audit.Read(audit.File(dir)); len(recs) > 0 {
		t.Errorf("it wrote %d records, %v", len(recs), err)
	}
}
