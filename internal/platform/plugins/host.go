// Package plugins implements the Bonnyread WASI reactor host and its v1 ABI.
package plugins

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

const (
	ABIVersion         = 1
	DefaultMemoryPages = 256
	MaxMemoryPages     = 4096
	wasmPageBytes      = 64 * 1024
	defaultTimeout     = 30 * time.Second
)

// Host shares a disk-backed compilation cache across plug-in configurations.
// Create one per process. Close every Plugin before closing its Host.
type Host struct {
	cache wazero.CompilationCache
}

func NewHost(stateDir string) (*Host, error) {
	if stateDir == "" {
		return nil, errors.New("plug-in host requires a state directory")
	}
	cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(stateDir, "wasm-cache"))
	if err != nil {
		return nil, fmt.Errorf("open plug-in compilation cache: %w", err)
	}
	return &Host{cache: cache}, nil
}

func (h *Host) Close(ctx context.Context) error { return h.cache.Close(ctx) }

// Config contains the effective limits for one plug-in configuration. The
// caller applies any administrator cap before passing MemoryLimitPages here.
type Config struct {
	MemoryLimitPages uint32        // Zero uses DefaultMemoryPages.
	Timeout          time.Duration // Zero uses 30 seconds. Caller deadlines can shorten it.
	// Env binds the host functions of module bonny to this configuration's
	// grants and services. Nil grants nothing: only now_ms works.
	Env *Env
}

// Plugin owns a runtime and compiled guest for one plug-in configuration.
type Plugin struct {
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	config   Config
	env      *hostEnv
}

// Load compiles a reactor and checks its required export signatures. Guest
// code first runs in NewInstance.
func (h *Host) Load(ctx context.Context, wasm []byte, cfg Config) (*Plugin, error) {
	if cfg.MemoryLimitPages == 0 {
		cfg.MemoryLimitPages = DefaultMemoryPages
	}
	if cfg.MemoryLimitPages > MaxMemoryPages {
		return nil, fmt.Errorf("plug-in memory limit exceeds %d pages", MaxMemoryPages)
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("plug-in timeout must be positive")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}

	ctx = guestContext{ctx}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(cfg.MemoryLimitPages).
		WithCompilationCache(h.cache))
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(context.Background())
		return nil, fmt.Errorf("instantiate WASI: %w", err)
	}
	env := newHostEnv(cfg.Env)
	if err := instantiateHostModule(ctx, rt, env); err != nil {
		_ = rt.Close(context.Background())
		return nil, fmt.Errorf("instantiate host functions: %w", err)
	}
	compiled, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		_ = rt.Close(context.Background())
		return nil, fmt.Errorf("compile plug-in: %w", err)
	}
	if err := validateImports(compiled); err != nil {
		_ = rt.Close(context.Background())
		return nil, err
	}
	if err := validateExports(compiled); err != nil {
		_ = rt.Close(context.Background())
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = rt.Close(context.Background())
		return nil, err
	}
	return &Plugin{runtime: rt, compiled: compiled, config: cfg, env: env}, nil
}

func (p *Plugin) Close(ctx context.Context) error { return p.runtime.Close(ctx) }

// guestContext preserves cancellation and deadlines while keeping caller
// values out of wazero. In particular, a context value can supply a WASI
// socket configuration even when the module has no filesystem config. Only
// keys that implement [CallKey] reach host functions.
type guestContext struct{ context.Context }

func (c guestContext) Value(key any) any {
	if _, ok := key.(CallKey); ok {
		return c.Context.Value(key)
	}
	return nil
}

// CallKey marks a context key whose value host functions may read during a
// guest call, such as the rate-limit lane of the call. wazero never sees
// other caller values.
type CallKey interface{ PluginCallKey() }

func validateExports(compiled wazero.CompiledModule) error {
	if compiled.ExportedMemories()["memory"] == nil {
		return errors.New("plug-in must export memory")
	}
	exports := compiled.ExportedFunctions()
	for _, want := range []struct {
		name            string
		params, results []api.ValueType
	}{
		{"_initialize", nil, nil},
		{"bonny_abi", nil, []api.ValueType{api.ValueTypeI32}},
		{"bonny_alloc", []api.ValueType{api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}},
		{"bonny_free", requestParams, nil},
		{"bonny_describe", nil, resultTypes},
		{"bonny_configure", requestParams, resultTypes},
	} {
		if !signatureMatches(exports[want.name], want.params, want.results) {
			return fmt.Errorf("missing or invalid plug-in export %q", want.name)
		}
	}
	if test := exports["bonny_test"]; test != nil && !signatureMatches(test, requestParams, resultTypes) {
		return errors.New("invalid plug-in export \"bonny_test\"")
	}
	return nil
}

// validateImports rejects a module that imports anything other than WASI
// preview 1 and the known functions of module bonny, so an unknown host
// function fails at install rather than at first instantiation.
func validateImports(compiled wazero.CompiledModule) error {
	known := map[string]bool{"now_ms": true, "result_take": true}
	for _, name := range hostFunctions {
		known[name] = true
	}
	for _, fn := range compiled.ImportedFunctions() {
		module, name, _ := fn.Import()
		switch {
		case module == wasi_snapshot_preview1.ModuleName:
		case module == HostModule && known[name]:
		default:
			return fmt.Errorf("plug-in imports unknown function %s.%s", module, name)
		}
	}
	if len(compiled.ImportedMemories()) != 0 {
		return errors.New("plug-in must not import memory")
	}
	return nil
}

func signatureMatches(fn api.FunctionDefinition, params, results []api.ValueType) bool {
	return fn != nil && slices.Equal(fn.ParamTypes(), params) && slices.Equal(fn.ResultTypes(), results)
}

// NewInstance starts a reactor under the same execution limit as an ABI call,
// runs _initialize once and verifies its ABI version.
func (p *Plugin) NewInstance(ctx context.Context) (*Instance, error) {
	ctx, cancel := context.WithTimeout(guestContext{ctx}, p.config.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stderr := new(guestStderr)
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithStartFunctions().
		WithSysWalltime().
		WithSysNanotime().
		WithRandSource(rand.Reader).
		WithStderr(stderr)
	mod, err := p.runtime.InstantiateModule(ctx, p.compiled, cfg)
	if err != nil {
		return nil, executionError(ctx, "instantiate reactor", err, stderr)
	}
	i := &Instance{
		module:     mod,
		env:        p.env,
		stderr:     stderr,
		timeout:    p.config.Timeout,
		inputLimit: int(p.config.MemoryLimitPages) * wasmPageBytes,
	}
	if _, err := mod.ExportedFunction("_initialize").Call(ctx); err != nil {
		return nil, i.discard(ctx, "_initialize", err)
	}
	version, err := mod.ExportedFunction("bonny_abi").Call(ctx)
	if err != nil {
		return nil, i.discard(ctx, "bonny_abi", err)
	}
	if uint32(version[0]) != ABIVersion {
		_ = i.Close(context.Background())
		return nil, fmt.Errorf("unsupported plug-in ABI %d, want %d", uint32(version[0]), ABIVersion)
	}
	return i, nil
}
