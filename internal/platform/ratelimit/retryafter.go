package ratelimit

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxRetryAfter = 30 * Day

// ParseRetryAfter reads the Retry-After header of a response as a wait from
// now, at most 30 days. An HTTP date is measured from the response's Date
// header when it has one, so that node clock skew does not matter.
func ParseRetryAfter(response *http.Response) (time.Duration, bool) {
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(min(seconds, int64(maxRetryAfter/time.Second))) * time.Second, true
	}
	date, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	from, err := http.ParseTime(response.Header.Get("Date"))
	if err != nil {
		from = time.Now()
	}
	return min(max(date.Sub(from), 0), maxRetryAfter), true
}

// ResponseCooldown says whether a response calls for a cooldown (PLT-131) and
// for how long: a usable Retry-After, else fallback for a 429 or 503.
func ResponseCooldown(response *http.Response, fallback time.Duration) (time.Duration, bool) {
	wait, ok := ParseRetryAfter(response)
	if ok && wait > 0 {
		return wait, true
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable {
		return fallback, true
	}
	return 0, false
}
