package tmdb

import (
	"testing"
	"time"
)

func TestRequestLimiterInteractiveReserve(t *testing.T) {
	interval := 30 * time.Millisecond
	limiter := requestLimiter{interval: interval}
	now := time.Unix(1, 0)
	if delay := limiter.admit(now, false); delay != 0 {
		t.Fatalf("first background request waited %v", delay)
	}
	if delay := limiter.admit(now.Add(interval), false); delay != interval/3 {
		t.Fatalf("background request after one interval waited %v, want %v", delay, interval/3)
	}
	if delay := limiter.admit(now.Add(interval), true); delay != 0 {
		t.Fatalf("interactive request delayed by background pacing: %v", delay)
	}
	now = now.Add(time.Second)
	limiter.interactiveWait = 1
	if delay := limiter.admit(now, false); delay == 0 {
		t.Fatal("background request took the slot of a waiting interactive request")
	}
	if delay := limiter.admit(now, true); delay != 0 {
		t.Fatalf("interactive request waited for background: %v", delay)
	}
}
