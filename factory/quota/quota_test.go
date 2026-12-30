package quota

import (
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
)

var now = time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)

func headers(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

// The names and the forms of the values are those of the public documentation of both APIs.
func TestFromHeaders(t *testing.T) {
	for name, c := range map[string]struct {
		h       http.Header
		window  string // empty: no limit
		percent int
		reset   time.Time
	}{
		"Anthropic": {headers("anthropic-ratelimit-input-tokens-limit", "50000", "anthropic-ratelimit-input-tokens-remaining", "10000", "anthropic-ratelimit-input-tokens-reset", "2026-12-30T16:00:48Z"),
			"input tokens", 80, now.Add(48 * time.Second)},
		"OpenAI": {headers("x-ratelimit-limit-tokens", "150000", "x-ratelimit-remaining-tokens", "149984", "x-ratelimit-reset-tokens", "6m0s"),
			"tokens", 0, now.Add(6 * time.Minute)},
		"nothing left": {headers("x-ratelimit-limit-requests", "60", "x-ratelimit-remaining-requests", "0", "x-ratelimit-reset-requests", "1s"),
			"requests", 100, now.Add(time.Second)},
		"no time":              {headers("x-ratelimit-limit-requests", "60", "x-ratelimit-remaining-requests", "30", "x-ratelimit-reset-requests", "soon"), "requests", 50, time.Time{}},
		"no headers":           {headers("Retry-After", "5"), "", 0, time.Time{}},
		"only a part":          {headers("x-ratelimit-limit-requests", "60"), "", 0, time.Time{}},
		"no limit":             {headers("x-ratelimit-limit-requests", "0", "x-ratelimit-remaining-requests", "0"), "", 0, time.Time{}},
		"more than all":        {headers("x-ratelimit-limit-requests", "60", "x-ratelimit-remaining-requests", "61"), "", 0, time.Time{}},
		"below zero":           {headers("x-ratelimit-limit-requests", "60", "x-ratelimit-remaining-requests", "-1"), "", 0, time.Time{}},
		"in a year":            {headers("x-ratelimit-limit-requests", "60", "x-ratelimit-remaining-requests", "1", "x-ratelimit-reset-requests", "9000h"), "", 0, time.Time{}},
		"an undocumented name": {headers("anthropic-ratelimit-unified-5h-utilization", "0.5"), "", 0, time.Time{}},
	} {
		got := FromHeaders("p/m", c.h, now)
		if c.window == "" {
			if len(got) > 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Window != c.window || got[0].Percent() != c.percent || !got[0].Reset.Equal(c.reset) || !got[0].Key || got[0].Provider != "p/m" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestFromClaudeCode(t *testing.T) {
	event := func(info string) string {
		return `{"type":"rate_limit_event","rate_limit_info":` + info + `,"uuid":"u","session_id":"s"}`
	}
	for name, c := range map[string]struct {
		line, window string
		percent      int
	}{
		"a warning":            {event(`{"status":"allowed_warning","resetsAt":1798653600,"rateLimitType":"five_hour","utilization":0.85,"isUsingOverage":false}`), FiveHours, 85},
		"no share":             {event(`{"status":"allowed","resetsAt":1798653600,"rateLimitType":"seven_day"}`), Week, -1},
		"refused":              {event(`{"status":"rejected","resetsAt":1798653600,"rateLimitType":"seven_day","overageStatus":"rejected"}`), Week, 100},
		"only a status":        {event(`{"status":"allowed"}`), "", 0},
		"no window":            {event(`{"status":"allowed_warning","resetsAt":1798653600,"utilization":0.85}`), "", 0},
		"an unknown window":    {event(`{"status":"allowed","resetsAt":1798653600,"rateLimitType":"<script>"}`), "", 0},
		"percent, not a share": {event(`{"status":"allowed","resetsAt":1798653600,"rateLimitType":"five_hour","utilization":85}`), "", 0},
		"below zero":           {event(`{"status":"allowed","resetsAt":1798653600,"rateLimitType":"five_hour","utilization":-0.1}`), "", 0},
		"milliseconds":         {event(`{"status":"allowed","resetsAt":1798653600000,"rateLimitType":"five_hour","utilization":0.5}`), "", 0},
		"the largest number":   {event(`{"status":"allowed","resetsAt":9223372036854775807,"rateLimitType":"five_hour","utilization":0.5}`), "", 0},
		"long ago":             {event(`{"status":"allowed","resetsAt":1,"rateLimitType":"five_hour","utilization":0.5}`), "", 0},
		"a text for a number":  {event(`{"status":"allowed","rateLimitType":"five_hour","utilization":"0.5"}`), "", 0},
		"no JSON":              {`{"type":"rate_limit_event",`, "", 0},
		"another event":        {`{"type":"assistant","rate_limit_info":{"rateLimitType":"five_hour","utilization":0.5}}`, "", 0},
	} {
		l, ok := FromClaudeCode([]byte(c.line), now)
		if ok != (c.window != "") {
			t.Errorf("%s: %v %+v", name, ok, l)
		} else if ok && (l.Provider != Claude || l.Window != c.window || l.Percent() != c.percent || l.Key || !l.Reset.Equal(time.Unix(1798653600, 0))) {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

func TestSaveRefusesWhatCannotBeTrue(t *testing.T) {
	now := time.Now()
	good := Limit{Provider: "p", Window: "w", Used: new(0.5), Reset: now.Add(time.Hour)}
	for name, change := range map[string]func(*Limit){
		"good (control)": func(*Limit) {},
		"no provider":    func(l *Limit) { l.Provider = " \u202e" },
		"no window":      func(l *Limit) { l.Window = "" },
		"NaN":            func(l *Limit) { l.Used = new(math.NaN()) },
		"too much":       func(l *Limit) { l.Used = new(1.01) },
		"nothing in it":  func(l *Limit) { l.Used, l.Reset = nil, time.Time{} },
		"from tomorrow":  func(l *Limit) { l.Seen, l.Reset = now.Add(24*time.Hour), now.Add(25*time.Hour) },
		"in a year":      func(l *Limit) { l.Reset = now.AddDate(1, 0, 0) },
		"over long ago":  func(l *Limit) { l.Reset = now.Add(-2 * time.Hour) },
	} {
		l, data := good, t.TempDir()
		change(&l)
		err := Save(data, l)
		got, _ := Newest(data, now)
		if want := name == "good (control)"; (err == nil) != want || (len(got) == 1) != want {
			t.Errorf("%s: %v %+v", name, err, got)
		}
	}
	if Save("", good) == nil {
		t.Error("written without a data folder")
	}
}

func TestNewest(t *testing.T) {
	now, data := time.Now(), t.TempDir()
	reset := now.Add(time.Hour)
	save := func(l Limit) {
		t.Helper()
		if err := Save(data, l); err != nil {
			t.Fatal(err)
		}
	}
	save(Limit{Provider: Claude, Window: FiveHours, Used: new(0.6), Reset: reset, Seen: now.Add(-time.Minute)})
	save(Limit{Provider: Claude, Window: FiveHours, Used: new(0.3), Reset: reset, Seen: now.Add(-time.Hour)}) // it came late
	save(Limit{Provider: Claude, Window: FiveHours, Reset: reset, Seen: now})                                 // it knows no share
	save(Limit{Provider: Claude, Window: Week, Used: new(0.9), Seen: now.Add(-40 * 24 * time.Hour)})          // too old
	save(Limit{Provider: strings.Repeat("x", 5000) + "\n", Window: "a\x1b[31m\u202e  b", Used: new(0.1)})
	os.WriteFile(filepath.Join(data, "quota", "broken.json"), []byte(`{"provider":`), 0o600)
	os.WriteFile(filepath.Join(data, "quota", "wrong.json"), []byte(`{"provider":"p","window":"w","used":7,"seen":"2026-01-01T00:00:00Z"}`), 0o600)
	got, err := Newest(data, now)
	if err != nil || len(got) != 2 {
		t.Fatal(err, got)
	}
	for _, l := range got {
		if l.Provider == Claude && l.Percent() != 60 || l.Provider != Claude && (len(l.Provider) != maxName || l.Window != "a[31m b") {
			t.Errorf("%+v", l)
		}
	}
	save(Limit{Provider: Claude, Window: FiveHours, Reset: reset.Add(5 * time.Hour), Seen: now}) // the next window has a share of its own
	if got, _ = Newest(data, now); len(Near(got, now)) > 0 || got[0].Percent() == 60 || got[1].Percent() == 60 {
		t.Errorf("%+v", got)
	}
}

func TestNear(t *testing.T) {
	for name, c := range map[string]struct {
		l    Limit
		want bool
	}{
		"79":                {Limit{Used: new(0.799), Reset: now.Add(time.Hour), Seen: now}, false},
		"80":                {Limit{Used: new(0.8), Reset: now.Add(time.Hour), Seen: now}, true},
		"started again":     {Limit{Used: new(0.9), Reset: now, Seen: now.Add(-time.Hour)}, false},
		"old, without time": {Limit{Used: new(0.9), Seen: now.Add(-time.Hour)}, false},
		"new, without time": {Limit{Used: new(0.9), Seen: now}, true},
		"an API key":        {Limit{Used: new(0.9), Reset: now.Add(time.Hour), Seen: now, Key: true}, false},
		"no share":          {Limit{Reset: now.Add(time.Hour), Seen: now}, false},
	} {
		if got := len(Near([]Limit{c.l}, now)) == 1; got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestShow(t *testing.T) {
	now, data := time.Now(), t.TempDir()
	c := &config.Config{Models: map[string]config.Model{"writer": {Harness: "codex", Provider: "openai", Model: "gpt-x", Key: "env:PROOFMILL_SECRET"}, "planner": {Provider: "stub"}}}
	for _, l := range []Limit{{Provider: Claude, Window: FiveHours, Used: new(0.42), Reset: now.Add(time.Hour)},
		{Provider: Claude, Window: Week, Used: new(0.97), Reset: now.Add(-time.Hour), Seen: now.Add(-50*time.Hour - time.Second)},
		{Provider: Claude, Window: "week, Opus", Reset: now.Add(-time.Minute), Seen: now.Add(-time.Hour)}} {
		if err := Save(data, l); err != nil {
			t.Fatal(err)
		}
	}
	all, err := All(data, c, now)
	if err != nil {
		t.Fatal(err)
	}
	var text, asJSON strings.Builder
	if err := show(&text, all, now, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"42 %", "97 % before it started again", "50h0m ago", "less than a minute ago"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("no %q in\n%s", want, &text)
		}
	}
	if n := strings.Count(text.String(), "not reported"); n != 3 || strings.Contains(text.String(), "not reported before") || !strings.Contains(text.String(), "openai/gpt-x") {
		t.Errorf("%d providers without a report in\n%s", n, &text)
	}
	if err := show(&asJSON, all, now, true); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Limits []struct {
			Provider string
			Used     *float64
			Reported bool
			Again    bool `json:"started_again"`
		}
	}
	if err := json.Unmarshal([]byte(asJSON.String()), &out); err != nil || len(out.Limits) != 5 {
		t.Fatal(err, asJSON.String())
	}
	if l := out.Limits; *l[0].Used != 0.42 || !l[0].Reported || !l[1].Again || l[2].Used != nil || l[3].Provider != Codex || l[3].Reported || l[3].Used != nil {
		t.Error(asJSON.String())
	}
	if s := text.String() + asJSON.String(); strings.Contains(s, "SECRET") {
		t.Error("the name of the key is shown")
	}
}

func TestNamesFromOutsideDoNotFillTheDisk(t *testing.T) {
	now, data := time.Now(), t.TempDir()
	save := func(i int) error {
		return Save(data, Limit{Provider: "p", Window: strconv.Itoa(i), Used: new(0.5)})
	}
	for i := range most {
		if err := save(i); err != nil {
			t.Fatal(err)
		}
	}
	if save(most) == nil {
		t.Error("one too many was written")
	}
	if err := save(0); err != nil {
		t.Error("a known limit:", err)
	}
	list, _ := os.ReadDir(filepath.Join(data, "quota"))
	old := now.Add(-longest - time.Hour)
	os.Chtimes(filepath.Join(data, "quota", list[0].Name()), old, old)
	if err := save(most); err != nil {
		t.Error("an old one makes room:", err)
	}
}
