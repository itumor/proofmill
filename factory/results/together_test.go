package results

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReposTogether(t *testing.T) {
	const plan = `plan {"plan":{"changes":[{"repo":"a/app"},{"repo":"a/web"}]}}`
	c := *cfg
	c.Routes = append(c.Routes[:0:0], route("Shop", "a/app"))
	c.Routes[0].To.Repos = []string{"a/app", "a/web"}
	for reason, want := range map[string]string{
		`refused: check "plan of a/web: fits" failed with exit code 1, before the change 1`: "a check of a/web did not pass",
		`refused: check "plan of a/web: review" failed with exit code 1`:                    "a check of a/web did not pass",
		`refused: check "plan of a/web: x of a/app: y" failed with exit code 1`:             "a check of a/web did not pass",
		`refused: check "plan of a/web: fits" failed with exit code 137, before 1`:          causes["memory"].Text + " (a check of a/web)",
		`refused: check "plan: plan of a/web: fits" failed with exit code 1`:                "a check did not pass", // of one repo alone
	} {
		detail := func(v any) string { b, _ := json.Marshal(v); return string(b) }
		j := one(t, &c, begin.Add(time.Hour), start, plan, allowed, passed,
			"round "+detail(map[string]any{"repo": "a/web", "refused": reason, "evidence": []any{map[string]string{"name": "x"}}}),
			"job.refused "+detail(map[string]any{"result": map[string]string{"reason": reason}}))
		if got := j.Line(); got != "stopped at Checks, because "+want || j.Next == "" {
			t.Errorf("%s: %q, wanted %q", reason, got, want)
		}
		var out strings.Builder
		Sum([]*Job{j}, begin.Add(time.Hour), 30, "").Text(&out)
		if !strings.Contains(out.String(), "1 at Checks: "+want+". Newest: a-app-1") {
			t.Errorf("%s: the report says\n%s", reason, out.String())
		}
	}
	if causes["check"].Text != "a check did not pass" {
		t.Error("the text for all other jobs changed")
	}
}
