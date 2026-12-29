package settings_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestClearanceClaimSerializesHostAndRespectsSolverCapacity(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testClearanceCapacity(t, db, db)
}

func TestPostgresClearanceClaimAcrossNodes(t *testing.T) {
	dsn := storetest.PostgresDSN(t)
	config, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var nodes [2]*store.Store
	for i := range nodes {
		if nodes[i], err = store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{}); err != nil {
			t.Fatal(err)
		}
		defer nodes[i].Close()
	}
	testClearanceCapacity(t, nodes[0], nodes[1])
}

func testClearanceCapacity(t *testing.T, first, second *store.Store) {
	t.Helper()
	stores := []settings.ClearanceStore{{DB: first.State.DB, Node: "node-a"}, {DB: second.State.DB, Node: "node-b"}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var running, peak, calls atomic.Int32
	solve := func(ctx context.Context) (httpx.Clearance, error) {
		calls.Add(1)
		count := running.Add(1)
		for prior := peak.Load(); count > prior && !peak.CompareAndSwap(prior, count); prior = peak.Load() {
		}
		defer running.Add(-1)
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return httpx.Clearance{}, ctx.Err()
		case <-timer.C:
		}
		return httpx.Clearance{
			Cookie: &http.Cookie{Name: "cf_clearance", Value: "synthetic"}, UserAgent: "synthetic",
			ExpiresAt: time.Now().Add(time.Hour),
		}, nil
	}
	// The claim names the configured node while the solve runs (PLT-062).
	_, err := stores[1].Solve(ctx, httpx.ClearanceKey{Origin: "https://node.invalid", Egress: "direct"}, "",
		"node-solver", 1, 2*time.Second, func(ctx context.Context) (httpx.Clearance, error) {
			var holder string
			if err := first.State.DB.QueryRowContext(ctx, `SELECT lock_holder FROM solver_clearances
				WHERE origin = 'https://node.invalid'`).Scan(&holder); err != nil {
				return httpx.Clearance{}, err
			}
			if !strings.HasPrefix(holder, "node-b:") {
				t.Errorf("lock holder %q does not name node-b", holder)
			}
			return httpx.Clearance{Cookie: &http.Cookie{Name: "cf_clearance", Value: "synthetic"},
				ExpiresAt: time.Now().Add(time.Hour)}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for i, origin := range []string{"https://a.invalid", "https://a.invalid", "https://b.invalid"} {
		wait.Go(func() {
			c, err := stores[i%2].Solve(ctx, httpx.ClearanceKey{Origin: origin, Egress: "direct"}, "",
				"same-solver", 1, 2*time.Second, solve)
			if err != nil || c.Cookie == nil {
				t.Errorf("claim result: clearance present=%t, %v", c.Cookie != nil, err)
			}
		})
	}
	wait.Wait()
	if calls.Load() != 2 || peak.Load() != 1 {
		t.Fatalf("got %d solves, peak %d, want 2 and 1", calls.Load(), peak.Load())
	}
}
