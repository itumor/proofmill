package proxy

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// longestLimit is a little more than a month. A time behind it is a mistake of the server.
const longestLimit = 32 * 24 * time.Hour

// limitEnd returns when the usage limit behind an answer with status 429 ends. It is zero when the
// server names no time that can be right.
func limitEnd(h http.Header, now time.Time) time.Time {
	usable := func(at time.Time) bool { return at.After(now) && at.Before(now.Add(longestLimit)) }
	if at, err := http.ParseTime(h.Get("Retry-After")); err == nil && usable(at) {
		return at.UTC()
	} else if at := moment(h.Get("Retry-After"), now); usable(at) {
		return at
	}
	// The server names a time for each of its limits, also for those that are not reached. The last one of
	// those that are used up counts. When none says so, the first of all does: asking too early costs little.
	var spent, first time.Time
	for k := range h {
		name := strings.ToLower(k)
		used := ""
		switch {
		case strings.HasPrefix(name, "anthropic-ratelimit-") && strings.HasSuffix(name, "-reset"):
			limit := strings.TrimSuffix(name, "reset")
			if used = h.Get(limit + "remaining"); h.Get(limit+"status") == "rejected" {
				used = "0"
			}
		case strings.HasPrefix(name, "x-ratelimit-reset-"):
			used = h.Get("x-ratelimit-remaining-" + strings.TrimPrefix(name, "x-ratelimit-reset-"))
		default:
			continue
		}
		at := moment(h.Get(k), now)
		if !usable(at) {
			continue
		}
		if used == "0" && at.After(spent) {
			spent = at
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	if !spent.IsZero() {
		return spent
	}
	return first
}

// moment reads the forms in which servers name a time: RFC 3339, a duration such as 6m0s, and a number of
// seconds from now or since 1970. It is zero for anything else.
func moment(s string, now time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339, s); err == nil {
		return at.UTC()
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		switch {
		case n >= 1e9 && n < 1e11:
			return time.Unix(int64(n), 0).UTC()
		case n > 0 && n < longestLimit.Seconds():
			return now.Add(time.Duration(n * float64(time.Second))).UTC()
		}
		return time.Time{}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(d).UTC()
	}
	return time.Time{}
}

// limited reports that a usage limit stopped a call. Counting tokens has limits of its own, so a free
// call says nothing about the model.
func (m *Model) limited(model string, resp *http.Response, free bool) {
	if resp != nil && resp.StatusCode == http.StatusTooManyRequests && !free {
		m.report(Event{Type: "paused", Model: model, Until: limitEnd(resp.Header, m.now())})
	}
}
