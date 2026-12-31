package quota

import (
	"testing"
	"time"
)

// both is a line of Claude Code 2.1.358 with a subscription, with other times and without fields that have no use here.
const both = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798690200,"rateLimitType":"five_hour","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":1798690200,"status":"allowed"},"seven_day":{"utilization":0.04,"resetsAt":1799258400,"status":"allowed"}}}}`

type wantLimit struct {
	window  string
	percent int
	reset   int64
}

func checkLimits(t *testing.T, name, line string, want ...wantLimit) {
	t.Helper()
	got := LimitsFromClaudeCode([]byte(line), now)
	if len(got) != len(want) {
		t.Errorf("%s: %d limits, not %d: %+v", name, len(got), len(want), got)
		return
	}
	for i, w := range want {
		if l := got[i]; l.Provider != Claude || l.Key || l.Window != w.window || l.Percent() != w.percent || !l.Reset.Equal(time.Unix(w.reset, 0)) || !l.Seen.Equal(now) {
			t.Errorf("%s: %+v, not %+v", name, l, w)
		}
	}
	if l, ok := FromClaudeCode([]byte(line), now); ok != (len(want) > 0) || ok && l.Window != want[0].window {
		t.Errorf("%s: the first one is %v %+v", name, ok, l)
	}
}

func TestClaudeCodeReportsBothWindows(t *testing.T) {
	checkLimits(t, "the line", both, wantLimit{FiveHours, 8, 1798690200}, wantLimit{Week, 4, 1799258400})
}

func event(info string) string {
	return `{"type":"rate_limit_event","rate_limit_info":` + info + `}`
}

func TestClaudeCodeChecksEachWindowForItself(t *testing.T) {
	const good = `"seven_day":{"utilization":0.04,"resetsAt":1799258400,"status":"allowed"}`
	week := wantLimit{Week, 4, 1799258400}
	for name, bad := range map[string]string{
		"a share above 1":     `"five_hour":{"utilization":8,"resetsAt":1798690200}`,
		"a share below 0":     `"five_hour":{"utilization":-0.1,"resetsAt":1798690200}`,
		"a text for a share":  `"five_hour":{"utilization":"0.08","resetsAt":1798690200}`,
		"milliseconds":        `"five_hour":{"utilization":0.08,"resetsAt":1798690200000}`,
		"long ago":            `"five_hour":{"utilization":0.08,"resetsAt":1}`,
		"no object":           `"five_hour":7`,
		"an unknown window":   `"<script>":{"utilization":0.08,"resetsAt":1798690200}`,
		"an unknown bad name": `"ten_years":"x"`,
	} {
		checkLimits(t, name, event(`{"status":"allowed","unifiedWindows":{`+bad+`,`+good+`}}`), week)
		if name != "an unknown window" && name != "an unknown bad name" {
			checkLimits(t, name+", named", event(`{"status":"allowed","resetsAt":1798690200,"rateLimitType":"five_hour","unifiedWindows":{`+bad+`,`+good+`}}`), week)
		}
	}
	checkLimits(t, "a wrong week", event(`{"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":1798690200},"seven_day":{"utilization":4,"resetsAt":1799258400}}}`), wantLimit{FiveHours, 8, 1798690200})
	checkLimits(t, "a wrong share in the event itself", event(`{"rateLimitType":"five_hour","utilization":"x","unifiedWindows":{"five_hour":{"resetsAt":1798690200},`+good+`}}`), week)
	checkLimits(t, "an unknown named window", event(`{"rateLimitType":"<script>","resetsAt":1798690200,"utilization":0.5,"unifiedWindows":{`+good+`}}`), week)
	checkLimits(t, "only unknown windows", event(`{"unifiedWindows":{"ten_years":{"utilization":0.08,"resetsAt":1798690200}}}`))
}

func TestClaudeCodeShareOfTheNamedWindow(t *testing.T) {
	const five, seven = 1798690200, 1799258400
	for name, c := range map[string]struct {
		info string
		want []wantLimit
	}{
		"the share in unifiedWindows counts": {`{"rateLimitType":"five_hour","utilization":0.5,"resetsAt":1798653600,"unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":1798690200}}}`,
			[]wantLimit{{FiveHours, 8, five}}},
		"also when the refusal has one": {`{"status":"rejected","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.99,"resetsAt":1798690200,"status":"rejected"}}}`,
			[]wantLimit{{FiveHours, 99, five}}},
		"the time of the event when the window has none": {`{"rateLimitType":"five_hour","resetsAt":1798690200,"unifiedWindows":{"five_hour":{"utilization":0.08}}}`,
			[]wantLimit{{FiveHours, 8, five}}},
		"no share there": {`{"rateLimitType":"five_hour","utilization":0.5,"resetsAt":1798690200,"unifiedWindows":{"five_hour":{"status":"allowed"}}}`,
			[]wantLimit{{FiveHours, 50, five}}},
		"not there, and first": {`{"rateLimitType":"seven_day","utilization":0.5,"resetsAt":1799258400,"unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":1798690200}}}`,
			[]wantLimit{{Week, 50, seven}, {FiveHours, 8, five}}},
		"the event is a refusal of its own window only": {`{"status":"rejected","rateLimitType":"seven_day","resetsAt":1799258400,"unifiedWindows":{"five_hour":{"resetsAt":1798690200,"status":"allowed"},"seven_day":{"resetsAt":1799258400}}}`,
			[]wantLimit{{Week, 100, seven}, {FiveHours, -1, five}}},
		"a refused window": {`{"status":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.08,"resetsAt":1798690200},"seven_day":{"resetsAt":1799258400,"status":"rejected"}}}`,
			[]wantLimit{{FiveHours, 8, five}, {Week, 100, seven}}},
		"unifiedWindows is no object": {`{"rateLimitType":"five_hour","utilization":0.5,"resetsAt":1798690200,"unifiedWindows":[1]}`,
			[]wantLimit{{FiveHours, 50, five}}},
	} {
		checkLimits(t, name, event(c.info), c.want...)
	}
}
