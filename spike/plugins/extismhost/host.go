// Package extismhost wraps github.com/extism/go-sdk with the same surface as
// bonnyhost so the measurements compare like with like.
package extismhost

import (
	"context"
	"crypto/rand"
	"io"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/tetratelabs/wazero"
)

// Config is per plug-in.
type Config struct {
	// CloseOnContextDone is passed through PluginConfig.RuntimeConfig.
	// Extism also forces it on when ManifestTimeout > 0.
	CloseOnContextDone bool
	ManifestTimeout    time.Duration
	MaxPages           uint32 // Manifest.Memory.MaxPages (a runtime-wide limit)
	Cache              wazero.CompilationCache
	Log                func(level extism.LogLevel, msg string)
	KV                 map[string]string
	Stderr             io.Writer
}

// Plugin is an extism.CompiledPlugin (which owns its own wazero runtime).
type Plugin struct {
	compiled *extism.CompiledPlugin
	cfg      Config
}

// Load compiles the guest.
func Load(ctx context.Context, wasm []byte, cfg Config) (*Plugin, error) {
	m := extism.Manifest{
		Wasm:    []extism.Wasm{extism.WasmData{Data: wasm}},
		Timeout: uint64(cfg.ManifestTimeout / time.Millisecond),
	}
	if cfg.MaxPages > 0 {
		m.Memory = &extism.ManifestMemory{MaxPages: cfg.MaxPages}
	}
	rc := wazero.NewRuntimeConfig().WithCloseOnContextDone(cfg.CloseOnContextDone)
	if cfg.Cache != nil {
		rc = rc.WithCompilationCache(cfg.Cache)
	}
	kvGet := extism.NewHostFunctionWithStack("kv_get",
		func(_ context.Context, p *extism.CurrentPlugin, stack []uint64) {
			key, err := p.ReadString(stack[0])
			if err != nil {
				stack[0] = 0
				return
			}
			val, ok := cfg.KV[key]
			if !ok {
				stack[0] = 0
				return
			}
			off, err := p.WriteString(val)
			if err != nil {
				off = 0
			}
			stack[0] = off
		},
		[]extism.ValueType{extism.ValueTypePTR}, []extism.ValueType{extism.ValueTypePTR})
	c, err := extism.NewCompiledPlugin(ctx, m, extism.PluginConfig{EnableWasi: true, RuntimeConfig: rc}, []extism.HostFunction{kvGet})
	if err != nil {
		return nil, err
	}
	return &Plugin{compiled: c, cfg: cfg}, nil
}

// NewInstance creates a plug-in instance (guest module plus a fresh Extism
// kernel module). The guest's _initialize runs lazily on the first call.
func (p *Plugin) NewInstance(ctx context.Context) (*extism.Plugin, error) {
	mc := wazero.NewModuleConfig().WithSysWalltime().WithSysNanotime().WithRandSource(rand.Reader)
	if p.cfg.Stderr != nil {
		mc = mc.WithStderr(p.cfg.Stderr)
	}
	inst, err := p.compiled.Instance(ctx, extism.PluginInstanceConfig{ModuleConfig: mc})
	if err != nil {
		return nil, err
	}
	if p.cfg.Log != nil {
		inst.SetLogger(p.cfg.Log)
	}
	return inst, nil
}

// Close releases the runtime.
func (p *Plugin) Close(ctx context.Context) error { return p.compiled.Close(ctx) }
