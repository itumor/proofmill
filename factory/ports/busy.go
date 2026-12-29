package ports

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Busy says that a server answered "later", and how long to wait before the next try. GitHub uses
// 403 for its rate limits, and for a missing right too, where waiting does not help.
func Busy(r *http.Response, body []byte, try int) (bool, time.Duration) {
	spent := r.Header.Get("X-RateLimit-Remaining") == "0"
	limit := r.StatusCode == http.StatusTooManyRequests ||
		r.StatusCode == http.StatusForbidden && (spent || strings.Contains(strings.ToLower(string(body)), "rate limit"))
	if !limit && (r.StatusCode < 502 || r.StatusCode > 504) {
		return false, 0
	}
	delay := time.Duration(1<<try) * time.Second
	if s, err := strconv.Atoi(r.Header.Get("Retry-After")); err == nil && s >= 0 {
		delay = time.Duration(s) * time.Second
	} else if s, err := strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && spent {
		delay = max(time.Until(time.Unix(s, 0)), 0)
	}
	return true, min(delay, time.Minute)
}
