package plugins_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/bonnyhost"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
	spikewasm "github.com/gpdl49/bonnyread/spike/plugins/testdata/wasm"
)

func TestBonnyPoolThroughput(t *testing.T) {
	if !spikewasm.GuestsBuilt() {
		t.Skip("run ./scripts/build-guests.sh")
	}
	ctx := context.Background()
	payload := fixtures.ScorePayloadLine(fixtures.ReleaseTitle, fixtures.Candidates(32))
	for _, workers := range []int{1, 4, 16} {
		t.Run(coldWarmLabel("bonny", workers), func(t *testing.T) {
			measurePool(t, workers, func() (func(context.Context) error, func(), error) {
				host, err := bonnyhost.New(ctx, bonnyhost.Config{CloseOnContextDone: true, MemoryLimitPages: 256}, nil)
				if err != nil {
					return nil, nil, err
				}
				mod, err := host.Compile(ctx, "score", spikewasm.BonnyScore)
				if err != nil {
					host.Close(ctx)
					return nil, nil, err
				}
				pool, err := bonnyhost.NewPool(ctx, mod, workers)
				if err != nil {
					host.Close(ctx)
					return nil, nil, err
				}
				call := func(c context.Context) error {
					inst, err := pool.Borrow(c)
					if err != nil {
						return err
					}
					defer pool.Return(inst)
					_, err = bonnyhost.PackJSONCall(c, inst, "bonny_score", payload)
					return err
				}
				cleanup := func() {
					pool.Close(ctx)
					host.Close(ctx)
				}
				return call, cleanup, nil
			})
		})
	}
}

func TestExtismPoolThroughput(t *testing.T) {
	if !spikewasm.GuestsBuilt() {
		t.Skip("run ./scripts/build-guests.sh")
	}
	ctx := context.Background()
	payload := fixtures.ScorePayloadJSON(fixtures.ReleaseTitle, fixtures.Candidates(32))
	for _, workers := range []int{1, 4, 16} {
		t.Run(coldWarmLabel("extism", workers), func(t *testing.T) {
			measurePool(t, workers, func() (func(context.Context) error, func(), error) {
				p, err := extism.NewPlugin(ctx, spikewasm.ExtismScoreGo, extism.Manifest{}, nil, extism.PluginConfig{EnableWasi: true})
				if err != nil {
					return nil, nil, err
				}
				var mu sync.Mutex
				call := func(c context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					_, _, err := p.CallWithContext(c, "score_subtitles", payload)
					return err
				}
				return call, func() { p.Close(ctx) }, nil
			})
		})
	}
}

func coldWarmLabel(stack string, workers int) string {
	return stack + "-workers-" + itoa(workers)
}

func measurePool(t *testing.T, workers int, setup func() (call func(context.Context) error, cleanup func(), err error)) {
	t.Helper()
	const ops = 200
	call, cleanup, err := setup()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// Cold: first call after setup.
	coldStart := time.Now()
	if err := call(context.Background()); err != nil {
		t.Fatal(err)
	}
	cold := time.Since(coldStart)

	var count atomic.Int64
	errCh := make(chan error, workers)
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if count.Add(1) > ops {
					return
				}
				if err := call(context.Background()); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			t.Fatal(e)
		}
	}
	elapsed := time.Since(start)
	t.Logf("cold=%s throughput=%.1f calls/s workers=%d", cold, float64(ops)/elapsed.Seconds(), workers)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}