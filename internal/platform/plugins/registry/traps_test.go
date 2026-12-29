package registry

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestRecordTrapWindow(t *testing.T) {
	eachDialect(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		now := time.Unix(1_800_000_000, 0)
		r := &Registry{Store: s, Now: func() time.Time { return now }}
		for want := 1; want <= 3; want++ {
			if n, err := r.RecordTrap(ctx, "v1", 10*time.Minute); err != nil || n != want {
				t.Fatalf("trap %d: %d %v", want, n, err)
			}
			now = now.Add(4 * time.Minute)
		}
		// The first trap (12 minutes ago) has left the window.
		if n, err := r.RecordTrap(ctx, "v1", 10*time.Minute); err != nil || n != 3 {
			t.Fatalf("after expiry: %d %v", n, err)
		}
		if n, err := r.RecordTrap(ctx, "v2", 10*time.Minute); err != nil || n != 1 {
			t.Fatalf("other version: %d %v", n, err)
		}
		if err := r.ClearTraps(ctx, "v1"); err != nil {
			t.Fatal(err)
		}
		if n, err := r.RecordTrap(ctx, "v1", 10*time.Minute); err != nil || n != 1 {
			t.Fatalf("after clear: %d %v", n, err)
		}
	})
}
