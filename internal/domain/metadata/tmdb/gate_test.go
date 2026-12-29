package tmdb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// fakeGate stands in for the shared cooldown gate (MET-083).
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	gate := &fakeGate{}
	client, err := New(Config{Origin: server.URL, RequestsPerSecond: 1000, Gate: gate,
		Credentials: func(context.Context) (string, error) { return fixtureToken, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	ref := metadata.Ref{Source: SourceID, Kind: metadata.Movie, ID: "1"}
	for range 2 {
		_, err := client.Fetch(t.Context(), ref, metadata.FetchOpts{})
		if _, ok := errors.AsType[*metadata.ThrottledError](err); !ok {
			t.Fatalf("Fetch() = %v, want ThrottledError", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("TMDb received %d requests, want 1: the second must wait for the cooldown", calls.Load())
	}
	if len(gate.waits) != 1 || gate.waits[0] != 120*time.Second || gate.reason[0] != "HTTP 429" {
		t.Fatalf("cooldowns = %v %v", gate.waits, gate.reason)
	}
}
