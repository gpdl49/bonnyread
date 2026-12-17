package plugins_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	extism "github.com/extism/go-sdk"
	"github.com/tetratelabs/wazero"

	"github.com/gpdl49/bonnyread/spike/plugins/bonnyhost"
	"github.com/gpdl49/bonnyread/spike/plugins/extismhost"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

// The two options under test.
const (
	abiBonny  = "bonny"  // custom ABI on wazero
	abiExtism = "extism" // Extism Go SDK
)

var abis = []string{abiBonny, abiExtism}

// hostCfg is the union of both options' settings.
type hostCfg struct {
	closeOnDone     bool
	manifestTimeout time.Duration // Extism only
	memPages        uint32
	cache           wazero.CompilationCache
	kv              map[string]string
	logs            *logSink
	stderr          *bytes.Buffer
}

type logSink struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logSink) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, s)
}

func (l *logSink) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.msgs)
}

// plugin and instance hide which option is in use.
type plugin interface {
	instance(ctx context.Context) (instance, error)
	minPages() uint32
	close(ctx context.Context)
}

type instance interface {
	// call runs one of: score, roundtrip, fill, spin.
	call(ctx context.Context, fn string, in []byte) ([]byte, error)
	close(ctx context.Context)
}

var guestCache sync.Map

func guest(tb testing.TB, abi string) []byte {
	tb.Helper()
	if b, ok := guestCache.Load(abi); ok {
		return b.([]byte)
	}
	b, err := fixtures.Guest(abi)
	if err != nil {
		tb.Fatal(err)
	}
	guestCache.Store(abi, b)
	return b
}

func load(tb testing.TB, ctx context.Context, abi string, cfg hostCfg) plugin {
	tb.Helper()
	p, err := loadErr(ctx, guest(tb, abi), abi, cfg)
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

func loadErr(ctx context.Context, wasm []byte, abi string, cfg hostCfg) (plugin, error) {
	switch abi {
	case abiBonny:
		c := bonnyhost.Config{CloseOnContextDone: cfg.closeOnDone, MemoryLimitPages: cfg.memPages, Cache: cfg.cache, KV: cfg.kv}
		if cfg.logs != nil {
			c.Log = func(level uint32, msg string) { cfg.logs.add(fmt.Sprintf("%d %s", level, msg)) }
		}
		if cfg.stderr != nil {
			c.Stderr = cfg.stderr
		}
		p, err := bonnyhost.Load(ctx, wasm, c)
		if err != nil {
			return nil, err
		}
		return bonnyPlugin{p}, nil
	case abiExtism:
		c := extismhost.Config{CloseOnContextDone: cfg.closeOnDone, ManifestTimeout: cfg.manifestTimeout, MaxPages: cfg.memPages, Cache: cfg.cache, KV: cfg.kv}
		if cfg.logs != nil {
			c.Log = func(level extism.LogLevel, msg string) { cfg.logs.add(fmt.Sprintf("%s %s", level, msg)) }
		}
		if cfg.stderr != nil {
			c.Stderr = cfg.stderr
		}
		p, err := extismhost.Load(ctx, wasm, c)
		if err != nil {
			return nil, err
		}
		return extismPlugin{p}, nil
	}
	return nil, fmt.Errorf("unknown abi %q", abi)
}

type bonnyPlugin struct{ p *bonnyhost.Plugin }

func (b bonnyPlugin) instance(ctx context.Context) (instance, error) {
	i, err := b.p.NewInstance(ctx)
	if err != nil {
		return nil, err
	}
	return bonnyInstance{i}, nil
}
func (b bonnyPlugin) minPages() uint32          { return b.p.MemoryMinPages() }
func (b bonnyPlugin) close(ctx context.Context) { _ = b.p.Close(ctx) }

type bonnyInstance struct{ i *bonnyhost.Instance }

var bonnyFns = map[string]uint32{"score": bonnyhost.FnScore, "roundtrip": bonnyhost.FnRoundtrip, "fill": bonnyhost.FnFill, "spin": bonnyhost.FnSpin, "score-host": bonnyhost.FnScoreHost}

func (b bonnyInstance) call(ctx context.Context, fn string, in []byte) ([]byte, error) {
	return b.i.Call(ctx, bonnyFns[fn], in)
}
func (b bonnyInstance) close(ctx context.Context) { _ = b.i.Close(ctx) }

type extismPlugin struct{ p *extismhost.Plugin }

func (e extismPlugin) instance(ctx context.Context) (instance, error) {
	i, err := e.p.NewInstance(ctx)
	if err != nil {
		return nil, err
	}
	return extismInstance{i}, nil
}

// Extism does not expose the compiled module, so the guest's declared memory
// is read with a throwaway wazero compile.
func (e extismPlugin) minPages() uint32 {
	ctx := context.Background()
	rt := wazero.NewRuntime(ctx)
	defer rt.Close(ctx)
	b, _ := fixtures.Guest(abiExtism)
	m, err := rt.CompileModule(ctx, b)
	if err != nil {
		return 0
	}
	for _, mem := range m.ExportedMemories() {
		return mem.Min()
	}
	return 0
}
func (e extismPlugin) close(ctx context.Context) { _ = e.p.Close(ctx) }

type extismInstance struct{ i *extism.Plugin }

var extismFns = map[string]string{"score": "score_subtitles", "roundtrip": "roundtrip", "fill": "fill_memory", "spin": "spin"}

func (e extismInstance) call(ctx context.Context, fn string, in []byte) ([]byte, error) {
	rc, out, err := e.i.CallWithContext(ctx, extismFns[fn], in)
	if err != nil {
		return nil, err
	}
	if rc != 0 {
		return nil, fmt.Errorf("extism: rc=%d", rc)
	}
	return out, nil
}
func (e extismInstance) close(ctx context.Context) { _ = e.i.Close(ctx) }

// stats summarises durations.
type stats struct{ min, p50, p95, max time.Duration }

func summarise(ds []time.Duration) stats {
	s := slices.Clone(ds)
	slices.Sort(s)
	q := func(f float64) time.Duration { return s[int(f*float64(len(s)-1)+0.5)] }
	return stats{min: s[0], p50: q(0.5), p95: q(0.95), max: s[len(s)-1]}
}

func firstLine(b *bytes.Buffer) string {
	if b == nil {
		return ""
	}
	line, _, _ := bytes.Cut(b.Bytes(), []byte("\n"))
	return string(line)
}

var errNotReturned = errors.New("call did not return")
