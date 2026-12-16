package plugins_test

import (
	"context"
	"errors"
	"testing"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/bonnyhost"
	spikewasm "github.com/gpdl49/bonnyread/spike/plugins/testdata/wasm"
)

func TestBonnyCustomTimeout(t *testing.T) {
	if len(spikewasm.BonnyLoop) == 0 {
		t.Fatal("missing loop wasm")
	}
	const deadline = 50 * time.Millisecond
	for _, closeOnDone := range []bool{true, false} {
		label := "closeOnDone=true"
		if !closeOnDone {
			label = "closeOnDone=false"
		}
		t.Run(label, func(t *testing.T) {
			ctx := context.Background()
			host, err := bonnyhost.New(ctx, bonnyhost.Config{
				CloseOnContextDone: closeOnDone,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close(ctx)
			mod, err := host.Compile(ctx, "loop", spikewasm.BonnyLoop)
			if err != nil {
				t.Fatal(err)
			}
			inst, err := mod.Instantiate(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer inst.Close(ctx)

			callCtx, cancel := context.WithTimeout(ctx, deadline)
			defer cancel()
			start := time.Now()
			err = bonnyhost.CallVoid(callCtx, inst, "bonny_run_loop")
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("expected timeout error")
			}
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				t.Logf("error type: %T %v", err, err)
			}
			if closeOnDone {
				if elapsed > deadline*4 {
					t.Fatalf("interrupt too slow: %v (deadline %v)", elapsed, deadline)
				}
			} else {
				t.Logf("without CloseOnContextDone elapsed=%v err=%v", elapsed, err)
			}
			t.Logf("bonny wazero interrupt latency %s closeOnDone=%v err=%v", elapsed, closeOnDone, err)
		})
	}
}

func TestExtismTimeout(t *testing.T) {
	if len(spikewasm.ExtismLoop) == 0 {
		t.Skip("run ./scripts/build-guests.sh for extism loop wasm")
	}
	const deadline = 50 * time.Millisecond
	ctx := context.Background()
	p, err := extism.NewPlugin(ctx, spikewasm.ExtismLoop, extism.Manifest{}, nil, extism.PluginConfig{
		EnableWasi: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)

	callCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	start := time.Now()
	_, _, err = p.CallWithContext(callCtx, "run_loop", nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error")
	}
	t.Logf("extism interrupt latency %s err=%v", elapsed, err)
}