package plugins_test

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/spike/plugins/bonnyhost"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

// TestGuestFootprint: per-instance linear memory of the Go guest under the
// design's default cap (256 pages = 16 MiB) after repeated 1,000-candidate
// calls. Bonny only: both guests use the same Go runtime and scoring code.
func TestGuestFootprint(t *testing.T) {
	ctx := context.Background()
	p, err := bonnyhost.Load(ctx, guest(t, abiBonny), bonnyhost.Config{CloseOnContextDone: true, MemoryLimitPages: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	inst, err := p.NewInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close(ctx)
	afterInit := inst.MemoryPages()
	payload := fixtures.ScorePayload(1000)
	for range 50 {
		if _, err := inst.Call(ctx, bonnyhost.FnScore, payload); err != nil {
			t.Fatalf("1,000-candidate call under a 16 MiB cap failed: %v", err)
		}
	}
	t.Logf("RESULT footprint abi=bonny cap_pages=256 min_pages=%d after_init_pages=%d after_50_calls_pages=%d payload_bytes=%d",
		p.MemoryMinPages(), afterInit, inst.MemoryPages(), len(payload))
}
