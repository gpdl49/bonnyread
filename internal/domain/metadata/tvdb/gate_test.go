package tvdb

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

type fakeGate struct {
	until  time.Time
	waits  []time.Duration
	reason []string
}

func (g *fakeGate) Admit(context.Context) error {
	if left := time.Until(g.until); left > 0 {
		return &metadata.ThrottledError{RetryAfter: left}
	}
	return nil
}

func (g *fakeGate) Throttled(_ context.Context, wait time.Duration, reason string) {
	g.waits, g.reason = append(g.waits, wait), append(g.reason, reason)
	g.until = time.Now().Add(max(wait, time.Minute))
}

func TestGateCooldown(t *testing.T) {
	var calls atomic.Int32
	client, store := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	gate := &fakeGate{}
	client.gate = gate
	if err := store.SaveToken(t.Context(), "invented-token", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := client.SeriesExtended(t.Context(), 101)
		if _, ok := errors.AsType[*metadata.ThrottledError](err); !ok {
			t.Fatalf("SeriesExtended() = %v, want ThrottledError", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("TVDB received %d requests, want 1", calls.Load())
	}
	// No Retry-After: the gate applies its default wait.
	if len(gate.waits) != 1 || gate.waits[0] != 0 || gate.reason[0] != "HTTP 503" {
		t.Fatalf("cooldowns = %v %v", gate.waits, gate.reason)
	}
}
