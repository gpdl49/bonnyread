package bonnyhost

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

const (
	DefaultMemoryPages = 256
	ImportModule       = "bonny"
)

// KV is a trivial in-memory key-value store for ABI ergonomics tests.
type KV map[string]string

// Config controls runtime and module limits.
type Config struct {
	CloseOnContextDone bool
	MemoryLimitPages   uint32
}

// Host runs Bonny ABI v1 guests on wazero.
type Host struct {
	cfg     Config
	runtime wazero.Runtime
	kv      KV
	logs    *[]string
	logMu   sync.Mutex
}

func New(ctx context.Context, cfg Config, kv KV) (*Host, error) {
	rcfg := wazero.NewRuntimeConfig().
		WithCloseOnContextDone(cfg.CloseOnContextDone)
	r := wazero.NewRuntimeWithConfig(ctx, rcfg)
	h := &Host{cfg: cfg, runtime: r, kv: kv}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, r); err != nil {
		_ = r.Close(ctx)
		return nil, err
	}
	if err := h.instantiateImports(ctx); err != nil {
		_ = r.Close(ctx)
		return nil, err
	}
	return h, nil
}

func (h *Host) Close(ctx context.Context) error {
	return h.runtime.Close(ctx)
}

func (h *Host) Runtime() wazero.Runtime { return h.runtime }

func (h *Host) instantiateImports(ctx context.Context) error {
	builder := h.runtime.NewHostModuleBuilder(ImportModule)
	builder.NewFunctionBuilder().
		WithParameterNames("level", "ptr", "len").
		WithGoModuleFunction(h.hostLog, []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{}).
		Export("log")
	builder.NewFunctionBuilder().
		WithParameterNames("key_ptr", "key_len", "val_ptr", "val_len").
		WithGoModuleFunction(h.hostKVSet, []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).
		Export("kv_set")
	builder.NewFunctionBuilder().
		WithParameterNames("key_ptr", "key_len", "out_ptr", "out_cap").
		WithGoModuleFunction(h.hostKVGet, []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI64}).
		Export("kv_get")
	_, err := builder.Instantiate(ctx)
	return err
}

func (h *Host) BindLogs(dst *[]string) { h.logs = dst }

func (h *Host) hostLog(ctx context.Context, mod api.Module, level, ptr, length uint32) {
	if h.logs == nil {
		return
	}
	msg, ok := mod.Memory().Read(ptr, length)
	if !ok {
		return
	}
	h.logMu.Lock()
	*h.logs = append(*h.logs, fmt.Sprintf("level=%d %s", level, string(msg)))
	h.logMu.Unlock()
}

func (h *Host) hostKVSet(ctx context.Context, mod api.Module, keyPtr, keyLen, valPtr, valLen uint32) uint32 {
	key, ok1 := mod.Memory().Read(keyPtr, keyLen)
	val, ok2 := mod.Memory().Read(valPtr, valLen)
	if !ok1 || !ok2 {
		return 1
	}
	if h.kv == nil {
		h.kv = KV{}
	}
	h.kv[string(key)] = string(val)
	return 0
}

func (h *Host) hostKVGet(ctx context.Context, mod api.Module, keyPtr, keyLen, outPtr, outCap uint32) uint64 {
	key, ok := mod.Memory().Read(keyPtr, keyLen)
	if !ok {
		return 0
	}
	if h.kv == nil {
		return 0
	}
	val := []byte(h.kv[string(key)])
	if len(val) > int(outCap) {
		return 0
	}
	if !mod.Memory().Write(outPtr, val) {
		return 0
	}
	return packPtrLen(outPtr, uint32(len(val)))
}

func packPtrLen(ptr, length uint32) uint64 {
	return (uint64(ptr) << 32) | uint64(length)
}

func unpackPtrLen(packed uint64) (ptr, length uint32) {
	return uint32(packed >> 32), uint32(packed)
}

// Module is one compiled guest plus a pool of instances.
type Module struct {
	compiled wazero.CompiledModule
	host     *Host
	name     string
}

func (h *Host) Compile(ctx context.Context, name string, wasm []byte) (*Module, error) {
	compiled, err := h.runtime.CompileModule(ctx, wasm)
	if err != nil {
		return nil, err
	}
	return &Module{compiled: compiled, host: h, name: name}, nil
}

func (m *Module) Instantiate(ctx context.Context) (api.Module, error) {
	cfg := wazero.NewModuleConfig().WithName(m.name)
	if m.host.cfg.MemoryLimitPages > 0 {
		cfg = cfg.WithMemoryLimitPages(m.host.cfg.MemoryLimitPages)
	}
	return m.host.runtime.InstantiateModule(ctx, m.compiled, cfg)
}

// Pool reuses module instances (one goroutine per borrowed instance).
type Pool struct {
	mod   *Module
	slots chan api.Module
}

func NewPool(ctx context.Context, mod *Module, size int) (*Pool, error) {
	if size < 1 {
		size = 1
	}
	p := &Pool{mod: mod, slots: make(chan api.Module, size)}
	for i := 0; i < size; i++ {
		inst, err := mod.Instantiate(ctx)
		if err != nil {
			p.Close(ctx)
			return nil, err
		}
		p.slots <- inst
	}
	return p, nil
}

func (p *Pool) Borrow(ctx context.Context) (api.Module, error) {
	select {
	case inst := <-p.slots:
		return inst, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Pool) Return(inst api.Module) {
	select {
	case p.slots <- inst:
	default:
		_ = inst.Close(context.Background())
	}
}

func (p *Pool) Close(ctx context.Context) {
	close(p.slots)
	for inst := range p.slots {
		_ = inst.Close(ctx)
	}
}

// CallPacked invokes an export that takes (ptr,len) i32 pair and returns u64 packed ptr|len.
func CallPacked(ctx context.Context, mod api.Module, export string, input []byte) ([]byte, error) {
	inPtr, err := WriteInput(ctx, mod, input)
	if err != nil {
		return nil, err
	}
	mem := mod.Memory()
	fn := mod.ExportedFunction(export)
	if fn == nil {
		return nil, fmt.Errorf("missing export %q", export)
	}
	results, err := fn.Call(ctx, uint64(inPtr), uint64(len(input)))
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("expected 1 result, got %d", len(results))
	}
	outPtr, outLen := unpackPtrLen(results[0])
	out, ok := mem.Read(outPtr, outLen)
	if !ok {
		return nil, errors.New("guest returned invalid ptr/len")
	}
	dup := make([]byte, len(out))
	copy(dup, out)
	return dup, nil
}

func CallVoid(ctx context.Context, mod api.Module, export string) error {
	fn := mod.ExportedFunction(export)
	if fn == nil {
		return fmt.Errorf("missing export %q", export)
	}
	_, err := fn.Call(ctx)
	return err
}

// WriteInput allocates guest memory with bonny_alloc and copies input.
func WriteInput(ctx context.Context, mod api.Module, input []byte) (uint32, error) {
	alloc := mod.ExportedFunction("bonny_alloc")
	if alloc == nil {
		return 0, errors.New("missing bonny_alloc")
	}
	results, err := alloc.Call(ctx, uint64(len(input)))
	if err != nil {
		return 0, err
	}
	ptr := uint32(results[0])
	if !mod.Memory().Write(ptr, input) {
		return 0, errors.New("write guest memory failed")
	}
	return ptr, nil
}

// ReadPackedResult decodes a u64 return value as ptr|len slice.
func ReadPackedResult(mod api.Module, packed uint64) ([]byte, error) {
	ptr, length := unpackPtrLen(packed)
	out, ok := mod.Memory().Read(ptr, length)
	if !ok {
		return nil, errors.New("invalid packed result")
	}
	dup := make([]byte, len(out))
	copy(dup, out)
	return dup, nil
}

// PackJSONCall runs a JSON in/out export.
func PackJSONCall(ctx context.Context, mod api.Module, export string, input []byte) ([]byte, error) {
	inPtr, err := WriteInput(ctx, mod, input)
	if err != nil {
		return nil, err
	}
	fn := mod.ExportedFunction(export)
	if fn == nil {
		return nil, fmt.Errorf("missing export %q", export)
	}
	results, err := fn.Call(ctx, uint64(inPtr), uint64(len(input)))
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("expected u64 result")
	}
	return ReadPackedResult(mod, results[0])
}