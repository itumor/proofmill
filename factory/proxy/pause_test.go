package proxy

import (
	"io"
	"net/http"
	"slices"
	"testing"
	"time"
)

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}
	return h
}

// full answers with 429 and these headers.
func full(pairs ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < len(pairs); i += 2 {
			w.Header().Set(pairs[i], pairs[i+1])
		}
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"from the first"}}`)
	}
}

func TestLimitNamesItsEnd(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		h    http.Header
		want time.Duration // from now; 0: no usable time
	}{
		"nothing":                 {headers(), 0},
		"seconds":                 {headers("Retry-After", "7200"), 2 * time.Hour},
		"a date":                  {headers("Retry-After", "Wed, 02 Jan 2030 05:00:00 GMT"), 2 * time.Hour},
		"a date that is over":     {headers("Retry-After", "Wed, 02 Jan 2030 01:00:00 GMT"), 0},
		"zero":                    {headers("Retry-After", "0"), 0},
		"below zero":              {headers("Retry-After", "-5"), 0},
		"no number":               {headers("Retry-After", "soon"), 0},
		"infinite":                {headers("Retry-After", "Inf"), 0},
		"not a number":            {headers("Retry-After", "NaN"), 0},
		"too far away":            {headers("Retry-After", "99999999"), 0},
		"Retry-After wins":        {headers("Retry-After", "60", "Anthropic-Ratelimit-Tokens-Reset", "2030-01-02T04:00:00Z"), time.Minute},
		"a bad one does not":      {headers("Retry-After", "soon", "Anthropic-Ratelimit-Tokens-Reset", "2030-01-02T04:00:00Z"), time.Hour},
		"anthropic, the used one": {headers("Anthropic-Ratelimit-Requests-Reset", "2030-01-02T03:01:00Z", "Anthropic-Ratelimit-Requests-Remaining", "9", "Anthropic-Ratelimit-Tokens-Reset", "2030-01-02T04:00:00Z", "Anthropic-Ratelimit-Tokens-Remaining", "0"), time.Hour},
		"anthropic, subscription": {headers("Anthropic-Ratelimit-Unified-5h-Reset", "1893560400", "Anthropic-Ratelimit-Unified-5h-Status", "rejected", "Anthropic-Ratelimit-Unified-7d-Reset", "1893900000", "Anthropic-Ratelimit-Unified-7d-Status", "allowed"), 2 * time.Hour},
		"openai, both used":       {headers("X-Ratelimit-Reset-Requests", "1s", "X-Ratelimit-Remaining-Requests", "0", "X-Ratelimit-Reset-Tokens", "6m0s", "X-Ratelimit-Remaining-Tokens", "0"), 6 * time.Minute},
		"none says it is used":    {headers("X-Ratelimit-Reset-Requests", "20s", "X-Ratelimit-Reset-Tokens", "6m0s"), 20 * time.Second},
		"reset too far away":      {headers("Anthropic-Ratelimit-Tokens-Reset", now.Add(40*day).Format(time.RFC3339)), 0},
	} {
		want := time.Time{}
		if c.want != 0 {
			want = now.Add(c.want)
		}
		if got := limitEnd(c.h, now); !got.Equal(want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}

	// The router hears it, behind the refusal.
	for _, named := range []bool{true, false} {
		answer, want := full(), time.Time{}
		if named {
			answer, want = full("Retry-After", "3600"), now.Add(time.Hour)
		}
		m, proxy, _, events := chained(t, Upstream{}, answer)
		m.now = func() time.Time { return now }
		if code, _ := post(t, proxy+"/v1/chat/completions", question); code != 429 {
			t.Error("the worker got", code)
		}
		if e := events(); len(e) != 2 || e[0].Type != "refused" || e[1].Type != "paused" || e[1].Model != "first" || !e[1].Until.Equal(want) {
			t.Errorf("named %v: %+v", named, e)
		}
	}
	// Control: another error is no limit.
	_, proxy, _, events := chained(t, Upstream{}, status(500))
	post(t, proxy+"/v1/chat/completions", question)
	if e := events(); len(e) != 1 || e[0].Type != "refused" {
		t.Errorf("status 500: %+v", e)
	}
}

func TestFailoverInsteadOfWaiting(t *testing.T) {
	m, proxy, models, events := chained(t, Upstream{Next: second}, full("Retry-After", "7200"))
	began := time.Now()
	if code, body := post(t, proxy+"/v1/chat/completions", question); code != 200 || body != answer || !slices.Equal(models(), []string{"first", "second"}) {
		t.Fatal(code, body, models())
	}
	e := events()
	if len(e) != 3 || e[0].Type != "usage" || e[0].USD != 0 || e[1].Type != "paused" || e[1].Model != "first" || e[1].Until.Before(began.Add(7199*time.Second)) || e[2].Type != "usage" || e[2].Model != "second" {
		t.Errorf("%+v", e)
	}
	if !near(m.reserved, 0) {
		t.Error("still reserved:", m.reserved)
	}

	// Without a second model the worker gets the refusal.
	_, proxy, models, _ = chained(t, Upstream{}, full("Retry-After", "7200"))
	if code, _ := post(t, proxy+"/v1/chat/completions", question); code != 429 || len(models()) != 1 {
		t.Error("without a second model:", code, models())
	}
}
