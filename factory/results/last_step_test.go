package results

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRetryShowsLastStep(t *testing.T) {
	const (
		failed = `recover {"step":"build","try":1,"limit":3,"cause":"exit code 1","last_step":"runs go"}`
		busy   = `recover {"step":"request","try":2,"limit":3,"cause":"EOF"}`
	)
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"a writer failed":     {[]string{start, plan, allowed, failed}, `"last_step":"runs go"`},
		"then the forge":      {[]string{start, plan, allowed, failed, passed, busy, opened}, `"last_step":"runs go"`},
		"no writer (control)": {[]string{start, plan, allowed, passed, busy}, ""},
		"a new run":           {[]string{start, plan, allowed, failed, `job.failed {}`, start}, ""},
	} {
		b, err := json.Marshal(one(t, cfg, begin.Add(time.Hour), c.lines...))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(b); !strings.Contains(got, c.want) || c.want == "" && strings.Contains(got, "last_step") {
			t.Errorf("%s: %s", name, got)
		}
	}
}
