package plugins_test

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/bonnyhost"
	spikewasm "github.com/gpdl49/bonnyread/spike/plugins/testdata/wasm"
)

func TestBonnyABIKVLog(t *testing.T) {
	if len(spikewasm.BonnyABI) == 0 {
		t.Skip("run ./scripts/build-guests.sh")
	}
	ctx := context.Background()
	kv := bonnyhost.KV{}
	var logs []string
	host, err := bonnyhost.New(ctx, bonnyhost.Config{CloseOnContextDone: true}, kv)
	if err != nil {
		t.Fatal(err)
	}
	host.BindLogs(&logs)
	defer host.Close(ctx)

	mod, err := host.Compile(ctx, "abi", spikewasm.BonnyABI)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := mod.Instantiate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close(ctx)

	in := []byte(`{"key":"lang","value":"eng"}`)
	out, err := bonnyhost.PackJSONCall(ctx, inst, "bonny_roundtrip", in)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "eng" {
		t.Fatalf("got %q want eng", out)
	}
	if len(logs) == 0 {
		t.Fatal("expected host log")
	}
	if kv["lang"] != "eng" {
		t.Fatalf("kv=%v", kv)
	}
}