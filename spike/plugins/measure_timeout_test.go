package plugins_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

const (
	timeoutDeadline = 100 * time.Millisecond
	hangGuard       = 2 * time.Second
)

func timeoutRuns() int {
	if n, err := strconv.Atoi(os.Getenv("SPIKE_TIMEOUT_RUNS")); err == nil && n > 0 {
		return n
	}
	return 20
}

// TestTimeout measures how long after its deadline a guest spinning in an
// infinite loop is interrupted (measurement 1). The close=off cases are not
// here: a guest that cannot be interrupted freezes the whole test process at
// the next GC, so cmd/hangprobe measures them in their own process.
func TestTimeout(t *testing.T) {
	cases := []struct {
		name string
		abi  string
		cfg  hostCfg
		// useCtx: the deadline comes from the call's context. Otherwise it
		// comes from Extism's Manifest.Timeout.
		useCtx      bool
		expectBreak bool
	}{
		{"bonny/ctx-deadline/close=on", abiBonny, hostCfg{closeOnDone: true}, true, true},
		{"extism/ctx-deadline/close=on", abiExtism, hostCfg{closeOnDone: true}, true, true},
		{"extism/manifest-timeout", abiExtism, hostCfg{manifestTimeout: timeoutDeadline}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			p := load(t, ctx, tc.abi, tc.cfg)
			runs := timeoutRuns()
			if !tc.expectBreak {
				runs = 1
			}
			var over []time.Duration
			var firstErr error
			for range runs {
				inst, err := p.instance(ctx)
				if err != nil {
					t.Fatal(err)
				}
				callCtx, cancel := ctx, context.CancelFunc(func() {})
				if tc.useCtx {
					callCtx, cancel = context.WithTimeout(ctx, timeoutDeadline)
				}
				done := make(chan error, 1)
				start := time.Now()
				go func() {
					_, err := inst.call(callCtx, "spin", []byte(`{}`))
					done <- err
				}()
				select {
				case err = <-done:
				case <-time.After(hangGuard):
					err = errNotReturned
				}
				elapsed := time.Since(start)
				cancel()
				if errors.Is(err, errNotReturned) {
					if tc.expectBreak {
						t.Fatalf("not interrupted within %s", hangGuard)
					}
					t.Logf("RESULT timeout case=%s deadline=%s interrupted=no waited=%s (goroutine leaked, still spinning)", tc.name, timeoutDeadline, hangGuard)
					return // do not close: the spinning call still owns the instance
				}
				if err == nil {
					t.Fatal("spin returned without error")
				}
				if firstErr == nil {
					firstErr = err
				}
				over = append(over, elapsed-timeoutDeadline)
				// The interrupted instance must be unusable; a fresh one must work.
				if _, err := inst.call(ctx, "score", fixtures.ScorePayload(10)); err == nil {
					t.Fatal("interrupted instance still accepted calls")
				}
				inst.close(ctx)
			}
			fresh, err := p.instance(ctx)
			if err != nil {
				t.Fatalf("host unhealthy after interruption: %v", err)
			}
			if _, err := fresh.call(ctx, "score", fixtures.ScorePayload(10)); err != nil {
				t.Fatalf("fresh instance failed after interruption: %v", err)
			}
			fresh.close(ctx)
			p.close(ctx)
			s := summarise(over)
			t.Logf("RESULT timeout case=%s deadline=%s interrupted=yes runs=%d overshoot_min=%s p50=%s p95=%s max=%s err=%q",
				tc.name, timeoutDeadline, len(over), s.min, s.p50, s.p95, s.max, firstErr)
		})
	}
}
