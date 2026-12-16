// Package bonnyhost runs "Bonny ABI v1" guests directly on wazero.
//
// ABI v1 (guest side, see guest/bonny):
//
//	export bonny_abi_version() -> u32            must return 1
//	export bonny_alloc(size u32) -> ptr u32      host writes the input here
//	export bonny_call(fn, ptr, len u32) -> u64   (ptr<<32 | len | errFlag)
//	import bonny.log(level, ptr, len u32)
//	import bonny.kv_get(key_ptr, key_len, out_ptr, out_cap u32) -> i64
package bonnyhost

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// ABIVersion is the only guest ABI this host accepts.
const ABIVersion = 1

const errFlag = 1 << 31

// Function ids understood by the spike guest.
const (
	FnScore     uint32 = 1
	FnRoundtrip uint32 = 2
	FnFill      uint32 = 3
	FnSpin      uint32 = 4
	FnScoreHost uint32 = 5
)

// GuestError is an error the guest reported through the ABI. The instance is
// still healthy after one.
type GuestError struct{ Msg string }

func (e *GuestError) Error() string { return "guest: " + e.Msg }

// Config is per plug-in. MemoryLimitPages is a wazero *runtime* setting, so
// each Plugin owns its own runtime.
type Config struct {
	CloseOnContextDone bool
	MemoryLimitPages   uint32 // 0 = wazero default (65536 pages, 4 GiB)
	Cache              wazero.CompilationCache
	Log                func(level uint32, msg string)
	KV                 map[string]string
	Stderr             io.Writer // guest stderr (Go runtime fatal errors land here)
}

// Plugin is one compiled guest in its own runtime.
type Plugin struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	cfg      Config
}

// Load creates the runtime, host imports and compiled module.
func Load(ctx context.Context, wasm []byte, cfg Config) (*Plugin, error) {
	rc := wazero.NewRuntimeConfig().WithCloseOnContextDone(cfg.CloseOnContextDone)
	if cfg.MemoryLimitPages > 0 {
		rc = rc.WithMemoryLimitPages(cfg.MemoryLimitPages)
	}
	if cfg.Cache != nil {
		rc = rc.WithCompilationCache(cfg.Cache)
	}
	rt := wazero.NewRuntimeWithConfig(ctx, rc)
	p := &Plugin{rt: rt, cfg: cfg}
	if err := p.init(ctx, wasm); err != nil {
		_ = rt.Close(ctx)
		return nil, err
	}
	return p, nil
}

func (p *Plugin) init(ctx context.Context, wasm []byte) error {
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, p.rt); err != nil {
		return err
	}
	_, err := p.rt.NewHostModuleBuilder("bonny").
		NewFunctionBuilder().WithFunc(p.hostLog).Export("log").
		NewFunctionBuilder().WithFunc(p.hostKVGet).Export("kv_get").
		NewFunctionBuilder().WithFunc(hostDistance).Export("distance").
		Instantiate(ctx)
	if err != nil {
		return err
	}
	p.compiled, err = p.rt.CompileModule(ctx, wasm)
	return err
}

func (p *Plugin) hostLog(_ context.Context, m api.Module, level, ptr, length uint32) {
	msg, ok := m.Memory().Read(ptr, length)
	if ok && p.cfg.Log != nil {
		p.cfg.Log(level, string(msg))
	}
}

func (p *Plugin) hostKVGet(_ context.Context, m api.Module, keyPtr, keyLen, outPtr, outCap uint32) int64 {
	key, ok := m.Memory().Read(keyPtr, keyLen)
	if !ok {
		return -1
	}
	val, found := p.cfg.KV[string(key)]
	if !found {
		return -1
	}
	if uint32(len(val)) <= outCap {
		m.Memory().WriteString(outPtr, val)
	}
	return int64(len(val))
}

func hostDistance(_ context.Context, m api.Module, aPtr, aLen, bPtr, bLen uint32) uint32 {
	a, ok1 := m.Memory().Read(aPtr, aLen)
	b, ok2 := m.Memory().Read(bPtr, bLen)
	if !ok1 || !ok2 {
		return 1 << 30
	}
	return uint32(Distance(a, b))
}

// Distance is the host-native case-insensitive Levenshtein distance.
func Distance(a, b []byte) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := range a {
		curr[0] = i + 1
		ca := lower(a[i])
		for j := range b {
			cost := 1
			if ca == lower(b[j]) {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, curr[j]+1, prev[j]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// MemoryMinPages reports the guest's declared initial memory.
func (p *Plugin) MemoryMinPages() uint32 {
	for _, m := range p.compiled.ExportedMemories() {
		return m.Min()
	}
	return 0
}

// Close releases the runtime and every instance in it.
func (p *Plugin) Close(ctx context.Context) error { return p.rt.Close(ctx) }

// Instance is one guest instance; use it from one goroutine at a time.
type Instance struct {
	mod   api.Module
	alloc api.Function
	call  api.Function
}

// NewInstance instantiates an anonymous instance, runs the reactor's
// _initialize and checks the ABI version.
func (p *Plugin) NewInstance(ctx context.Context) (*Instance, error) {
	mc := wazero.NewModuleConfig().
		WithName(""). // anonymous: many instances of one module per runtime
		WithStartFunctions("_initialize").
		WithSysWalltime().WithSysNanotime().WithRandSource(rand.Reader)
	if p.cfg.Stderr != nil {
		mc = mc.WithStderr(p.cfg.Stderr)
	}
	mod, err := p.rt.InstantiateModule(ctx, p.compiled, mc)
	if err != nil {
		return nil, err
	}
	inst := &Instance{mod: mod, alloc: mod.ExportedFunction("bonny_alloc"), call: mod.ExportedFunction("bonny_call")}
	ver := mod.ExportedFunction("bonny_abi_version")
	if ver == nil || inst.alloc == nil || inst.call == nil {
		_ = mod.Close(ctx)
		return nil, errors.New("guest does not implement Bonny ABI exports")
	}
	res, err := ver.Call(ctx)
	if err != nil || uint32(res[0]) != ABIVersion {
		_ = mod.Close(ctx)
		return nil, fmt.Errorf("unsupported guest ABI (err=%v)", err)
	}
	return inst, nil
}

// Call copies in into guest memory, invokes fn and copies the result out.
// A non-GuestError means the instance must be discarded.
func (i *Instance) Call(ctx context.Context, fn uint32, in []byte) ([]byte, error) {
	res, err := i.alloc.Call(ctx, uint64(len(in)))
	if err != nil {
		return nil, err
	}
	ptr := uint32(res[0])
	if !i.mod.Memory().Write(ptr, in) {
		return nil, errors.New("bonny_alloc returned an out-of-range pointer")
	}
	res, err = i.call.Call(ctx, uint64(fn), uint64(ptr), uint64(len(in)))
	if err != nil {
		return nil, err
	}
	outPtr, outLen := uint32(res[0]>>32), uint32(res[0])
	failed := outLen&errFlag != 0
	outLen &^= errFlag
	b, ok := i.mod.Memory().Read(outPtr, outLen)
	if !ok {
		return nil, errors.New("bonny_call returned an out-of-range result")
	}
	out := append([]byte(nil), b...)
	if failed {
		return nil, &GuestError{Msg: string(out)}
	}
	return out, nil
}

// Close closes the instance.
func (i *Instance) Close(ctx context.Context) error { return i.mod.Close(ctx) }

// MemoryPages reports the instance's current linear memory size in pages.
func (i *Instance) MemoryPages() uint32 { return i.mod.Memory().Size() / 65536 }
