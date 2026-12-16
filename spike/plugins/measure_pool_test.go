package plugins_test

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/pool"
)

// TestPoolDiscardsBrokenInstance: a timed-out instance is dropped and the
// next borrower transparently gets a fresh one.
func TestPoolDiscardsBrokenInstance(t *testing.T) {
	for _, abi := range abis {
		t.Run(abi, func(t *testing.T) {
			ctx := context.Background()
			p := load(t, ctx, abi, hostCfg{closeOnDone: true})
			defer p.close(ctx)
			pl, err := pool.New(ctx, 2, p.instance, func(i instance) { i.close(ctx) })
			if err != nil {
				t.Fatal(err)
			}
			defer pl.Close()
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			defer cancel()
			if err := pl.Do(callCtx, func(i instance) error {
				_, err := i.call(callCtx, "spin", []byte(`{}`))
				return err
			}); err == nil {
				t.Fatal("spin returned")
			}
			for range 4 {
				if err := pl.Do(ctx, func(i instance) error {
					_, err := i.call(ctx, "score", fixtures.ScorePayload(10))
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if got := pl.Discarded.Load(); got != 1 {
				t.Fatalf("discarded=%d want 1", got)
			}
		})
	}
}
