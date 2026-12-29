package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

// HostModule is the import module that holds every host function (PLT-141).
const HostModule = "bonny"

// Host function calling convention (ABI v1, PLT-147).
//
// A buffered host function has the signature
//
//	name(req_ptr, req_len, out_ptr, out_cap i32) -> i64
//
// The request is JSON in guest memory. The low 32 bits of the result are the
// response length, with bit 31 marking a UTF-8 error message, the same
// packing as guest results. A response that fits in out_cap is already
// written at out_ptr. A larger one stays pending on the instance until the
// guest allocates len bytes and calls result_take(ptr, len) -> i32, which
// copies it and returns 1. The next host call replaces a pending response,
// so a host operation never runs twice for one guest request.
//
// now_ms() -> i64 returns wall-clock milliseconds and has no buffers.
//
// A request pointer outside linear memory traps the guest. A refused grant,
// a missing service or a failed operation returns an error message and keeps
// the instance usable.
var hostFunctions = []string{
	"http_do",
	"captcha_solve",
	"kv_get", "kv_put", "kv_delete",
	"cache_get", "cache_set",
	"settings_get",
	"session_get", "session_set",
	"log",
	"regex_match", "regex_replace",
	"html_select",
	"parse_release",
	"archive_list", "archive_read",
}

var (
	// ErrNotGranted reports a host function outside the plug-in's grants.
	ErrNotGranted = errors.New("host function not granted")
	// ErrUnavailable reports a granted host function whose service the host
	// has not configured, for example captcha_solve without a solver.
	ErrUnavailable = errors.New("host service not configured")
)

// Env is the host side of one plug-in configuration. Grants come from the
// approved manifest: the caller passes the manifest version an administrator
// approved (PLT-146), never an unapproved upgrade. Nil services make their
// functions return ErrUnavailable.
type Env struct {
	// ParseRelease supplies the parse_release host function.
	ParseRelease func(kind, title string) (any, error)

	// ConfigID names the plug-in configuration in logs and cache keys.
	ConfigID string
	Manifest bundle.Manifest
	// Settings is this configuration's settings object, including declared
	// credentials, returned by settings_get.
	Settings json.RawMessage

	HTTP HTTPDoer
	// Solver sends a GET through the configuration's challenge solver
	// (PLT-123): it detects the challenge, solves or reuses a clearance and
	// replays. Nil makes the solver path of http_do unavailable.
	Solver   HTTPDoer
	KV       KVStore
	Cache    *NodeCache
	Session  SessionStore
	Captcha  CaptchaSolver
	Archives ArchiveLimits
	Logger   *slog.Logger
	// LogRate bounds log calls per second; zero uses 20 with a burst of 100.
	LogRate float64
	Now     func() time.Time
}

// KVStore is the per-configuration key-value store of kv_* (PLT-147). The
// store is already namespaced to one configuration. Put must enforce
// quotaBytes atomically across the configuration's keys and return
// ErrKVQuota when a write would exceed it.
type KVStore interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, value []byte, expires time.Time, quotaBytes int64) error
	Delete(ctx context.Context, key string) error
}

// ErrKVQuota reports a kv_put that would exceed the configuration's quota.
var ErrKVQuota = errors.New("kv quota exceeded")

// SessionStore exposes an indexer's shared tracker session (ACQ-024).
type SessionStore interface {
	Get(ctx context.Context) (json.RawMessage, error)
	Set(ctx context.Context, value json.RawMessage) error
}

// CaptchaSolver is the configured captcha-solving service (OPN-202).
type CaptchaSolver interface {
	Solve(ctx context.Context, kind, siteKey, pageURL string) (string, error)
}

type hostCall func(ctx context.Context, env *hostEnv, request []byte) (any, error)

var hostCalls = map[string]hostCall{
	"http_do":       callHTTP,
	"captcha_solve": callCaptcha,
	"kv_get":        callKVGet,
	"kv_put":        callKVPut,
	"kv_delete":     callKVDelete,
	"cache_get":     callCacheGet,
	"cache_set":     callCacheSet,
	"settings_get":  callSettings,
	"session_get":   callSessionGet,
	"session_set":   callSessionSet,
	"log":           callLog,
	"regex_match":   callRegexMatch,
	"regex_replace": callRegexReplace,
	"html_select":   callHTMLSelect,
	"parse_release": callParseRelease,
	"archive_list":  callArchiveList,
	"archive_read":  callArchiveRead,
}

// hostEnv adds the runtime state the host keeps for one configuration.
type hostEnv struct {
	Env
	log  *tokenBucket
	jar  *pluginJar
	http *pluginHTTP

	mu      sync.Mutex
	pending map[api.Module][]byte
}

func newHostEnv(env *Env) *hostEnv {
	if env == nil {
		env = &Env{}
	}
	e := &hostEnv{Env: *env, pending: map[api.Module][]byte{}}
	if e.Logger == nil {
		e.Logger = slog.Default()
	}
	e.Logger = e.Logger.With("plugin", e.Manifest.ID, "plugin_config", e.ConfigID)
	if e.Now == nil {
		e.Now = time.Now
	}
	rate := e.LogRate
	if rate <= 0 {
		rate = 20
	}
	e.log = newTokenBucket(rate, max(5*rate, 1), e.Now)
	e.jar = newPluginJar(e.KV)
	e.http = newPluginHTTP(&e.Env, e.jar)
	return e
}

func (e *hostEnv) forget(mod api.Module) {
	e.mu.Lock()
	delete(e.pending, mod)
	e.mu.Unlock()
}

// instantiateHostModule registers module bonny in rt with functions bound to
// env. It runs once per runtime, which is one plug-in configuration.
func instantiateHostModule(ctx context.Context, rt wazero.Runtime, env *hostEnv) error {
	b := rt.NewHostModuleBuilder(HostModule)
	b.NewFunctionBuilder().
		WithGoFunction(api.GoFunc(func(_ context.Context, stack []uint64) {
			stack[0] = api.EncodeI64(env.Now().UnixMilli())
		}), nil, []api.ValueType{api.ValueTypeI64}).
		WithResultNames("ms").
		Export("now_ms")
	b.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(env.take),
			[]api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}).
		WithParameterNames("ptr", "len").
		Export("result_take")
	for _, name := range hostFunctions {
		call := hostCalls[name]
		b.NewFunctionBuilder().
			WithGoModuleFunction(env.buffered(name, call),
				[]api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32},
				[]api.ValueType{api.ValueTypeI64}).
			WithParameterNames("req_ptr", "req_len", "out_ptr", "out_cap").
			Export(name)
	}
	_, err := b.Instantiate(ctx)
	return err
}

func (e *hostEnv) buffered(name string, call hostCall) api.GoModuleFunction {
	return api.GoModuleFunc(func(ctx context.Context, mod api.Module, stack []uint64) {
		reqPtr, reqLen := api.DecodeU32(stack[0]), api.DecodeU32(stack[1])
		outPtr, outCap := api.DecodeU32(stack[2]), api.DecodeU32(stack[3])
		mem := mod.Memory()
		view, ok := mem.Read(reqPtr, reqLen)
		if !ok {
			panic(fmt.Errorf("host function %s: request outside linear memory", name))
		}
		request := append([]byte(nil), view...)
		var response []byte
		failed := false
		result, err := call(ctx, e, request)
		if err == nil {
			response, err = json.Marshal(result)
		}
		if err != nil {
			failed = true
			response = []byte(err.Error())
			if len(response) == 0 {
				response = []byte("host function failed")
			}
		}
		if len(response) >= errorFlag {
			failed, response = true, []byte("host response exceeds the ABI v1 length limit")
		}
		e.mu.Lock()
		delete(e.pending, mod)
		e.mu.Unlock()
		if uint32(len(response)) <= outCap {
			if !mem.Write(outPtr, response) {
				panic(fmt.Errorf("host function %s: output buffer outside linear memory", name))
			}
		} else {
			e.mu.Lock()
			e.pending[mod] = response
			e.mu.Unlock()
		}
		packed := uint64(len(response))
		if failed {
			packed |= errorFlag
		}
		stack[0] = packed
	})
}

func (e *hostEnv) take(_ context.Context, mod api.Module, stack []uint64) {
	ptr, length := api.DecodeU32(stack[0]), api.DecodeU32(stack[1])
	e.mu.Lock()
	response, ok := e.pending[mod]
	if ok && uint32(len(response)) == length {
		delete(e.pending, mod)
	}
	e.mu.Unlock()
	if !ok || uint32(len(response)) != length {
		stack[0] = 0
		return
	}
	if !mod.Memory().Write(ptr, response) {
		panic(errors.New("result_take: buffer outside linear memory"))
	}
	stack[0] = 1
}

// decode parses a host function request, rejecting unknown members so a
// guest typo fails loudly.
func decode(request []byte, v any) error {
	if len(request) == 0 {
		request = []byte("{}")
	}
	if err := json.Unmarshal(request, v); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}
	return nil
}

func (e *hostEnv) caps() bundle.Capabilities {
	if e.Manifest.Capabilities == nil {
		return bundle.Capabilities{}
	}
	return *e.Manifest.Capabilities
}

func notGranted(fn, grant string) error {
	return fmt.Errorf("%w: %s requires %s", ErrNotGranted, fn, grant)
}

// tokenBucket is a small rate limiter for host-side throttles.
type tokenBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newTokenBucket(rate, burst float64, now func() time.Time) *tokenBucket {
	return &tokenBucket{rate: rate, burst: burst, tokens: burst, now: now}
}

func (b *tokenBucket) refill() time.Time {
	now := b.now()
	if !b.last.IsZero() {
		b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	}
	b.last = now
	return now
}

// allow takes a token if one is available.
func (b *tokenBucket) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill()
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// wait takes a token, sleeping until one is available or ctx ends.
func (b *tokenBucket) wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		b.refill()
		if b.tokens >= 1 {
			b.tokens--
			b.mu.Unlock()
			return nil
		}
		delay := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
		b.mu.Unlock()
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
			return fmt.Errorf("plug-in rate limit: %w", context.DeadlineExceeded)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
