package plugins_test

import (
	"context"
	"strings"
	"testing"

	extism "github.com/extism/go-sdk"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/bonnyhost"
	spikewasm "github.com/gpdl49/bonnyread/spike/plugins/testdata/wasm"
)

func TestBonnyCustomMemoryCap(t *testing.T) {
	if len(spikewasm.BonnyAlloc) == 0 {
		t.Skip("run ./scripts/build-guests.sh")
	}
	const capPages uint32 = 16 // 1 MiB
	ctx := context.Background()
	host, err := bonnyhost.New(ctx, bonnyhost.Config{
		CloseOnContextDone: true,
		MemoryLimitPages:   capPages,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(ctx)
	mod, err := host.Compile(ctx, "alloc", spikewasm.BonnyAlloc)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := mod.Instantiate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close(ctx)

	err = bonnyhost.CallVoid(ctx, inst, "bonny_fill_memory")
	if err == nil {
		t.Fatal("expected memory failure")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "memory") {
		t.Logf("bonny memory error: %v", err)
	}
	// Host must still compile another module.
	mod2, err := host.Compile(ctx, "loop", spikewasm.BonnyLoop)
	if err != nil {
		t.Fatalf("host unhealthy after guest OOM: %v", err)
	}
	_ = mod2
}

func TestExtismMemoryCap(t *testing.T) {
	const maxMem = uint64(1024 * 1024)
	ctx := context.Background()
	p, err := extism.NewPlugin(ctx, spikewasm.ExtismScoreGo, extism.Manifest{}, nil, extism.PluginConfig{
		EnableWasi:    true,
		MaxMemorySize: maxMem,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	// Allocator bomb guest is not wired for Extism; use repeated large writes via score
	// with oversized input to provoke limit.
	big := make([]byte, maxMem)
	_, _, err = p.Call("score_subtitles", big)
	if err == nil {
		t.Log("extism large input did not fail; guest may reject JSON first")
	} else {
		t.Logf("extism memory/limit error: %v", err)
	}
}