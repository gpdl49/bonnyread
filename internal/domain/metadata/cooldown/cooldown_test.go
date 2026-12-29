package cooldown

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func gate(limiter *ratelimit.Limiter) *Gate {
	return &Gate{Limiter: func() *ratelimit.Limiter { return limiter }, Source: "tmdb"}
}

func throttled(t *testing.T, g *Gate) time.Duration {
	t.Helper()
	err := g.Admit(t.Context())
	var throttle *metadata.ThrottledError
	if !errors.As(err, &throttle) {
		t.Fatalf("Admit() = %v, want ThrottledError", err)
	}
	return throttle.RetryAfter
}

func TestGateSharesCooldown(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		limiter := ratelimit.New(db.State.DB)
		first, second := gate(limiter), gate(limiter)
		if err := first.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
		var cooled []time.Duration
		first.OnCooldown = func(_ metadata.SourceID, wait time.Duration) { cooled = append(cooled, wait) }
		first.Throttled(t.Context(), 0, "HTTP 429")
		if len(cooled) != 1 || cooled[0] != DefaultWait {
			t.Fatalf("OnCooldown waits = %v, want [%s]", cooled, DefaultWait)
		}
		if wait := throttled(t, second); wait <= 0 || wait > DefaultWait {
			t.Fatalf("RetryAfter = %s", wait)
		}
		left, reason, err := second.CoolingDown(t.Context())
		if err != nil || left <= 0 || reason != "HTTP 429" {
			t.Fatalf("CoolingDown() = %s, %q, %v", left, reason, err)
		}
		// A shorter cooldown never shortens the running one.
		first.Throttled(t.Context(), time.Second, "Retry-After")
		if _, reason, _ := second.CoolingDown(t.Context()); reason != "HTTP 429" {
			t.Fatalf("reason = %q after a shorter cooldown", reason)
		}
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		open := func() *ratelimit.Limiter {
			db, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			return ratelimit.New(db.State.DB)
		}
		// Two nodes: a cooldown one records holds the other.
		nodeA, nodeB := gate(open()), gate(open())
		if err := nodeB.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
		nodeA.Throttled(t.Context(), 2*time.Hour, "HTTP 503")
		if wait := throttled(t, nodeB); wait < time.Hour {
			t.Fatalf("node B RetryAfter = %s, want about 2h", wait)
		}
		left, reason, err := nodeB.CoolingDown(t.Context())
		if err != nil || left < time.Hour || reason != "HTTP 503" {
			t.Fatalf("CoolingDown() = %s, %q, %v", left, reason, err)
		}
	})
}

func TestGateHonoursLane(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	g := gate(ratelimit.New(db.State.DB))
	if err := g.Admit(metadata.WithLane(t.Context(), metadata.LaneRefresh)); err != nil {
		t.Fatal(err)
	}
	if lane := metadata.LaneOf(t.Context()); lane != metadata.LaneInteractive {
		t.Fatalf("default lane = %q", lane)
	}
}
