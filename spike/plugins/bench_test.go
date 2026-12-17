package plugins_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/pool"
)

// BenchmarkNativeScore is the host-native baseline: 1,000 candidates scored
// in Go without WASM.
func BenchmarkNativeScore(b *testing.B) {
	cands := fixtures.Candidates(1000)
	for b.Loop() {
		fixtures.NativeBest(fixtures.ReleaseTitle, cands)
	}
}

// BenchmarkHotPath measures the cost of WithCloseOnContextDone (measurement 4).
// Every op scores 1,000 candidates against the release title:
//   - shape=batch: one call carrying all 1,000 candidates;
//   - shape=fine: 1,000 calls of one candidate each.
//
// Compare with: benchstat -col /close.
func BenchmarkHotPath(b *testing.B) {
	batch := fixtures.ScorePayload(1000)
	fine := fixtures.ScorePayloads(1000)
	for _, abi := range abis {
		for _, shape := range []string{"batch", "fine"} {
			for _, closeOnDone := range []bool{false, true} {
				name := fmt.Sprintf("abi=%s/shape=%s/close=%s", abi, shape, onOff(closeOnDone))
				b.Run(name, func(b *testing.B) {
					ctx := context.Background()
					p := load(b, ctx, abi, hostCfg{closeOnDone: closeOnDone})
					defer p.close(ctx)
					inst, err := p.instance(ctx)
					if err != nil {
						b.Fatal(err)
					}
					defer inst.close(ctx)
					// Deadline-bearing context, as production calls would have.
					callCtx, cancel := context.WithTimeout(ctx, time.Hour)
					defer cancel()
					if _, err := inst.call(callCtx, "score", batch); err != nil { // warm-up
						b.Fatal(err)
					}
					for b.Loop() {
						if shape == "batch" {
							if _, err := inst.call(callCtx, "score", batch); err != nil {
								b.Fatal(err)
							}
							continue
						}
						for _, in := range fine {
							if _, err := inst.call(callCtx, "score", in); err != nil {
								b.Fatal(err)
							}
						}
					}
				})
			}
		}
	}
}

// BenchmarkHotPathHostFn is the bonny batch shape with the Levenshtein loop
// moved into a host function (the guest keeps only the outer loop).
func BenchmarkHotPathHostFn(b *testing.B) {
	batch := fixtures.ScorePayload(1000)
	for _, closeOnDone := range []bool{false, true} {
		b.Run("abi=bonny/shape=batch-hostfn/close="+onOff(closeOnDone), func(b *testing.B) {
			ctx := context.Background()
			p := load(b, ctx, abiBonny, hostCfg{closeOnDone: closeOnDone})
			defer p.close(ctx)
			inst, err := p.instance(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer inst.close(ctx)
			callCtx, cancel := context.WithTimeout(ctx, time.Hour)
			defer cancel()
			for b.Loop() {
				if _, err := inst.call(callCtx, "score-host", batch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkStart compares start-up paths (measurement 3). Each op runs one
// 10-candidate score call. close=on throughout.
//   - mode=cold: new runtime, compile, instantiate, call, close;
//   - mode=cached: as cold, but with a warm in-memory compilation cache;
//   - mode=instance: plug-in already compiled; instantiate, call, close;
//   - mode=pooled: borrow a pre-warmed instance from a pool, call, return.
func BenchmarkStart(b *testing.B) {
	payload := fixtures.ScorePayload(10)
	for _, abi := range abis {
		b.Run("abi="+abi+"/mode=cold", func(b *testing.B) {
			ctx := context.Background()
			for b.Loop() {
				startOnce(b, ctx, abi, hostCfg{closeOnDone: true}, payload)
			}
		})
		b.Run("abi="+abi+"/mode=cached", func(b *testing.B) {
			ctx := context.Background()
			cache := wazero.NewCompilationCache()
			defer cache.Close(ctx)
			startOnce(b, ctx, abi, hostCfg{closeOnDone: true, cache: cache}, payload) // warm the cache
			for b.Loop() {
				startOnce(b, ctx, abi, hostCfg{closeOnDone: true, cache: cache}, payload)
			}
		})
		b.Run("abi="+abi+"/mode=instance", func(b *testing.B) {
			ctx := context.Background()
			p := load(b, ctx, abi, hostCfg{closeOnDone: true})
			defer p.close(ctx)
			for b.Loop() {
				inst, err := p.instance(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := inst.call(ctx, "score", payload); err != nil {
					b.Fatal(err)
				}
				inst.close(ctx)
			}
		})
		b.Run("abi="+abi+"/mode=pooled", func(b *testing.B) {
			ctx := context.Background()
			p := load(b, ctx, abi, hostCfg{closeOnDone: true})
			defer p.close(ctx)
			pl, err := pool.New(ctx, 1, p.instance, func(i instance) { i.close(ctx) })
			if err != nil {
				b.Fatal(err)
			}
			defer pl.Close()
			for b.Loop() {
				if err := pl.Do(ctx, func(i instance) error {
					_, err := i.call(ctx, "score", payload)
					return err
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func startOnce(b *testing.B, ctx context.Context, abi string, cfg hostCfg, payload []byte) {
	p := load(b, ctx, abi, cfg)
	inst, err := p.instance(ctx)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := inst.call(ctx, "score", payload); err != nil {
		b.Fatal(err)
	}
	inst.close(ctx)
	p.close(ctx)
}

// BenchmarkThroughput: N concurrent callers share a pool of N instances; each
// call scores 1,000 candidates (measurement 3). ns/op is wall time per call
// across all callers; calls/s is the aggregate rate.
func BenchmarkThroughput(b *testing.B) {
	payload := fixtures.ScorePayload(1000)
	for _, abi := range abis {
		for _, callers := range []int{1, 4, 16} {
			b.Run(fmt.Sprintf("abi=%s/callers=%d", abi, callers), func(b *testing.B) {
				ctx := context.Background()
				p := load(b, ctx, abi, hostCfg{closeOnDone: true})
				defer p.close(ctx)
				pl, err := pool.New(ctx, callers, p.instance, func(i instance) { i.close(ctx) })
				if err != nil {
					b.Fatal(err)
				}
				defer pl.Close()
				b.ResetTimer()
				start := time.Now()
				var next atomic.Int64
				var wg sync.WaitGroup
				for range callers {
					wg.Go(func() {
						for next.Add(1) <= int64(b.N) {
							callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
							err := pl.Do(callCtx, func(i instance) error {
								_, err := i.call(callCtx, "score", payload)
								return err
							})
							cancel()
							if err != nil {
								b.Error(err)
								return
							}
						}
					})
				}
				wg.Wait()
				b.ReportMetric(float64(b.N)/time.Since(start).Seconds(), "calls/s")
			})
		}
	}
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
