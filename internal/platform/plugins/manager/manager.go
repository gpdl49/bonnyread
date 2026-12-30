// Package manager runs enabled plug-ins: one wazero runtime and instance pool
// per plug-in configuration (PLT-139, PLT-150), trap counting and
// auto-disable (PLT-151), and version switching on plugin.changed with
// draining of the old version (PLT-152).
package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
)

const (
	DefaultConcurrency = 4
	DefaultTrapLimit   = 5
	DefaultTrapWindow  = 10 * time.Minute
	// DefaultCallTimeout bounds a call whose caller sets no deadline. Areas
	// set their own deadlines (PLT-150).
	DefaultCallTimeout = 30 * time.Second
	// compileTimeout bounds compiling a module on first use.
	compileTimeout = 2 * time.Minute
)

var (
	// ErrNotEnabled reports a call to a plug-in with no enabled, approved
	// version.
	ErrNotEnabled = errors.New("plug-in is not enabled")
)

// ConfigRef identifies one plug-in configuration, for example one
// subtitle-provider row. OwnerType and OwnerID namespace kv and the pool.
type ConfigRef struct {
	OwnerType string
	OwnerID   string
	// Settings, including declared credentials, are delivered to every new
	// instance at bonny_configure (PLT-148) and through settings_get.
	Settings json.RawMessage
	// Concurrency sizes the pool; zero uses 4.
	Concurrency int
	// ProxyID selects the configuration's egress (PLT-121); nil uses the
	// default egress for the plug-in's kind. SolverID selects the challenge solver for http_do's
	// solver path (PLT-123); nil leaves that path unavailable.
	ProxyID, SolverID *string
}

// fingerprint changes when anything an instance was built from changes.
func (c ConfigRef) fingerprint(egress string) [32]byte {
	h := sha256.New()
	h.Write(c.Settings)
	h.Write([]byte{0})
	h.Write([]byte(egress))
	for _, id := range []*string{c.ProxyID, c.SolverID} {
		h.Write([]byte{0})
		if id != nil {
			h.Write([]byte(*id))
		}
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func (c ConfigRef) key() string { return c.OwnerType + "\x00" + c.OwnerID }

// Services are the node's shared host services.
type Services struct {
	ParseRelease func(kind, title string) (any, error)
	Cache        *plugins.NodeCache
	Logger       *slog.Logger
	Archives     plugins.ArchiveLimits
	// HTTP builds the http_do client for a configuration. Nil uses
	// plugins.NewHTTPClient with default options.
	HTTP func(m bundle.Manifest, cfg ConfigRef) (plugins.HTTPDoer, error)
	// Session returns an indexer configuration's tracker session.
	Session func(cfg ConfigRef) plugins.SessionStore
	// KV returns a configuration's store. Nil uses the registry's database.
	KV func(cfg ConfigRef) plugins.KVStore
	// Outbound resolves a configuration's egress and challenge solver
	// (PLT-121, PLT-123). Nil uses no proxy and no solver.
	Outbound func(ctx context.Context, kind bundle.Kind, cfg ConfigRef) (*httpx.Proxy, *httpx.Solver, string, error)
}

// Manager owns the running plug-ins of one node. It is safe for concurrent
// use.
type Manager struct {
	Host     *plugins.Host
	Registry *registry.Registry
	Services Services
	// RateLimiter, when set, gives each configuration's http_do a global rate
	// key from the approved manifest (PLT-147). Nil uses a node-local bucket.
	// Ignored when Services.HTTP is set.
	RateLimiter RateLimiter
	// MaxMemoryMiB is the admin cap on plug-in memory (PLT-149); zero is
	// 256 MiB.
	MaxMemoryMiB uint32
	TrapLimit    int
	TrapWindow   time.Duration
	// OnFailure feeds an execution failure into the calling provider's
	// backoff (PLT-151). It runs synchronously after the call.
	OnFailure func(pluginID string, cfg ConfigRef, err error)
	Now       func() time.Time

	mu       sync.Mutex
	enabled  map[string]string // plug-in id → enabled version row id
	versions map[string]*version
	traps    map[string][]time.Time // version row id → recent failures
	closed   bool
	notify   chan struct{}
}

type version struct {
	id       string
	pluginID string
	manifest bundle.Manifest
	wasm     []byte
	// quotaSettings are the approved limit_from_setting values.
	quotaSettings approval.QuotaSettings
	pools         map[string]*pool
	active        sync.WaitGroup
	retired       bool
}

type pool struct {
	// ready closes when plugin or err is set by the creating call.
	ready    chan struct{}
	plugin   *plugins.Plugin
	err      error
	settings [sha256.Size]byte
	slots    chan struct{}
	active   sync.WaitGroup

	mu      sync.Mutex
	idle    []*plugins.Instance
	retired bool
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) logger() *slog.Logger {
	if m.Services.Logger != nil {
		return m.Services.Logger
	}
	return slog.Default()
}

// Call runs export on an instance of the enabled version of pluginID for cfg.
// The caller's deadline bounds the call (PLT-150). A trap, deadline or memory
// exhaustion discards the instance and counts toward auto-disable.
func (m *Manager) Call(ctx context.Context, pluginID string, cfg ConfigRef, export string, input json.RawMessage) (json.RawMessage, error) {
	v, p, err := m.acquire(ctx, pluginID, cfg)
	if err != nil {
		return nil, err
	}
	defer v.active.Done()
	defer p.active.Done()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCallTimeout)
		defer cancel()
	}
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-p.slots }()

	instance, err := p.take(ctx, cfg.Settings)
	if err == nil {
		var out json.RawMessage
		out, err = instance.Call(ctx, export, input)
		if err == nil || !isExecution(err) {
			p.put(instance)
			return out, err
		}
	}
	if isExecution(err) && !errors.Is(err, context.Canceled) {
		m.recordFailure(context.WithoutCancel(ctx), v, cfg, err)
	}
	return nil, err
}

func isExecution(err error) bool {
	var execution *plugins.ExecutionError
	return errors.As(err, &execution)
}

func (m *Manager) acquire(ctx context.Context, pluginID string, cfg ConfigRef) (*version, *pool, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, ErrNotEnabled
	}
	v := m.versions[pluginID]
	if v == nil {
		var err error
		if v, err = m.loadLocked(ctx, pluginID); err != nil {
			m.mu.Unlock()
			return nil, nil, err
		}
	}
	var proxy *httpx.Proxy
	var solver *httpx.Solver
	var egress string
	if m.Services.HTTP == nil && m.Services.Outbound != nil {
		var err error
		proxy, solver, egress, err = m.Services.Outbound(ctx, v.manifest.Kind, cfg)
		if err != nil {
			m.mu.Unlock()
			return nil, nil, fmt.Errorf("plug-in %s egress: %w", pluginID, err)
		}
	}
	sum := cfg.fingerprint(egress)
	p := v.pools[cfg.key()]
	if p != nil && p.settings != sum {
		// New settings: new instances, the old pool drains.
		delete(v.pools, cfg.key())
		go p.retire()
		p = nil
	}
	creator := p == nil
	if creator {
		concurrency := cfg.Concurrency
		if concurrency <= 0 {
			concurrency = DefaultConcurrency
		}
		p = &pool{settings: sum, slots: make(chan struct{}, concurrency), ready: make(chan struct{})}
		v.pools[cfg.key()] = p
	}
	v.active.Add(1)
	p.active.Add(1)
	m.mu.Unlock()

	if creator {
		// Compile outside the manager lock and outside the caller's deadline:
		// a short parse deadline must not fail every first call, and the
		// result is cached by hash for the next configuration (PLT-144).
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), compileTimeout)
		p.plugin, p.err = m.loadPlugin(loadCtx, v, cfg, proxy, solver)
		cancel()
		close(p.ready)
		if p.err != nil {
			m.mu.Lock()
			if v.pools[cfg.key()] == p {
				delete(v.pools, cfg.key())
			}
			m.mu.Unlock()
		}
	}
	select {
	case <-p.ready:
	case <-ctx.Done():
		p.active.Done()
		v.active.Done()
		return nil, nil, ctx.Err()
	}
	if p.err != nil {
		p.active.Done()
		v.active.Done()
		return nil, nil, p.err
	}
	return v, p, nil
}

// loadLocked fetches the enabled version of a plug-in; the module is
// compiled per configuration on first use and cached by hash (PLT-144).
func (m *Manager) loadLocked(ctx context.Context, pluginID string) (*version, error) {
	id, ok := m.enabled[pluginID]
	if !ok {
		enabled, err := m.Registry.EnabledVersions(ctx)
		if err != nil {
			return nil, err
		}
		m.enabled = enabled
		if id, ok = enabled[pluginID]; !ok {
			return nil, fmt.Errorf("%w: %s", ErrNotEnabled, pluginID)
		}
	}
	row, err := m.Registry.Module(ctx, id)
	if err != nil {
		return nil, err
	}
	if !row.Enabled || row.Granted == nil {
		delete(m.enabled, pluginID)
		return nil, fmt.Errorf("%w: %s", ErrNotEnabled, pluginID)
	}
	// BONNYREAD_PLUGINS_ALLOW is a runtime ceiling too (PLT-145): none runs only
	// first-party plug-ins, and an install accepted unverified runs only
	// while the policy is any.
	if row.Source != "builtin" {
		switch {
		case m.Registry.Policy == trust.AllowNone:
			return nil, fmt.Errorf("%w: %s: %v", ErrNotEnabled, pluginID, trust.ErrPolicyNone)
		case row.Granted.Unverified && m.Registry.Policy != trust.AllowAny:
			return nil, fmt.Errorf("%w: %s: %v", ErrNotEnabled, pluginID, trust.ErrUnsignedNeeds)
		}
	}
	v := &version{id: row.ID, pluginID: pluginID, manifest: row.Manifest, wasm: row.WASM, pools: map[string]*pool{}}
	if row.Granted != nil {
		v.quotaSettings = row.Granted.QuotaSettings
	}
	if m.versions == nil {
		m.versions = map[string]*version{}
	}
	m.versions[pluginID] = v
	return v, nil
}

func (m *Manager) memoryPages(manifest bundle.Manifest) uint32 {
	mib := uint32(16)
	if manifest.MemoryMiB != nil && *manifest.MemoryMiB != 0 {
		mib = *manifest.MemoryMiB
	}
	limit := m.MaxMemoryMiB
	if limit == 0 || limit > 256 {
		limit = 256
	}
	return min(mib, limit) * 16
}

func (m *Manager) loadPlugin(ctx context.Context, v *version, cfg ConfigRef, proxy *httpx.Proxy, solver *httpx.Solver) (*plugins.Plugin, error) {
	env := &plugins.Env{
		ParseRelease: m.Services.ParseRelease,
		ConfigID:     cfg.OwnerType + ":" + cfg.OwnerID,
		Manifest:     v.manifest,
		Settings:     cfg.Settings,
		Cache:        m.Services.Cache,
		Archives:     m.Services.Archives,
		Logger:       m.logger(),
	}
	if m.Services.KV != nil {
		env.KV = m.Services.KV(cfg)
	} else {
		env.KV = &registry.KV{Store: m.Registry.Store, OwnerType: cfg.OwnerType, OwnerID: cfg.OwnerID}
	}
	if m.Services.Session != nil && v.manifest.Kind == bundle.Indexer {
		env.Session = m.Services.Session(cfg)
	}
	if m.Services.HTTP != nil {
		client, err := m.Services.HTTP(v.manifest, cfg)
		if err != nil {
			return nil, err
		}
		env.HTTP = client
	} else {
		opts := plugins.HTTPOptions{Proxy: proxy}
		if m.RateLimiter != nil {
			// The rate key spaces requests; the node-local bucket is off.
			opts.BeforeRequest = func(context.Context) error { return nil }
		}
		client, err := plugins.NewHTTPClient(v.manifest, opts)
		if err != nil {
			return nil, err
		}
		env.HTTP = client
		var replay func(context.Context) error
		if m.RateLimiter != nil {
			key, err := RateKey(RateKeyName(cfg), v.manifest, v.quotaSettings)
			if err != nil {
				return nil, fmt.Errorf("plug-in %s rate key: %w", v.pluginID, err)
			}
			if err := m.RateLimiter.Register(ctx, key); err != nil {
				return nil, err
			}
			limited := &limitedHTTP{inner: client, limiter: m.RateLimiter, key: key.Key, lanes: len(key.Lanes) > 0}
			env.HTTP = limited
			replay = limited.acquire
		}
		if solver != nil && v.manifest.Capabilities != nil && v.manifest.Capabilities.Cloudflare {
			var doer plugins.HTTPDoer = &solverHTTP{solver: solver, client: client, beforeReplay: replay}
			if limited, ok := env.HTTP.(*limitedHTTP); ok {
				doer = &limitedHTTP{inner: doer, limiter: limited.limiter, key: limited.key, lanes: limited.lanes}
			}
			env.Solver = doer
		}
	}
	plugin, err := m.Host.Load(ctx, v.wasm, plugins.Config{MemoryLimitPages: m.memoryPages(v.manifest), Env: env})
	if err != nil {
		return nil, fmt.Errorf("load plug-in %s: %w", v.pluginID, err)
	}
	return plugin, nil
}

// take reuses an idle instance or starts and configures a new one. An
// instance serves one call at a time; callers hold a slot.
func (p *pool) take(ctx context.Context, settings json.RawMessage) (*plugins.Instance, error) {
	p.mu.Lock()
	if n := len(p.idle); n > 0 {
		instance := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return instance, nil
	}
	p.mu.Unlock()
	instance, err := p.plugin.NewInstance(ctx)
	if err != nil {
		return nil, err
	}
	if len(settings) == 0 {
		settings = json.RawMessage(`{}`)
	}
	if _, err := instance.Configure(ctx, settings); err != nil {
		if !isExecution(err) {
			_ = instance.Close(context.Background())
		}
		return nil, fmt.Errorf("configure plug-in: %w", err)
	}
	return instance, nil
}

func (p *pool) put(instance *plugins.Instance) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retired {
		_ = instance.Close(context.Background())
		return
	}
	p.idle = append(p.idle, instance)
}

// retire waits for in-flight calls, then closes the instances and runtime.
func (p *pool) retire() {
	p.mu.Lock()
	p.retired = true
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, instance := range idle {
		_ = instance.Close(context.Background())
	}
	p.active.Wait()
	<-p.ready
	if p.plugin != nil {
		_ = p.plugin.Close(context.Background())
	}
}

func (v *version) retire() {
	v.active.Wait()
	for _, p := range v.pools {
		p.retire()
	}
}

func (m *Manager) recordFailure(ctx context.Context, v *version, cfg ConfigRef, cause error) {
	if m.OnFailure != nil {
		m.OnFailure(v.pluginID, cfg, cause)
	}
	limit, window := m.TrapLimit, m.TrapWindow
	if limit <= 0 {
		limit = DefaultTrapLimit
	}
	if window <= 0 {
		window = DefaultTrapWindow
	}
	now := m.now()
	m.mu.Lock()
	if m.traps == nil {
		m.traps = map[string][]time.Time{}
	}
	recent := m.traps[v.id][:0:0]
	for _, at := range m.traps[v.id] {
		if now.Sub(at) < window {
			recent = append(recent, at)
		}
	}
	recent = append(recent, now)
	m.traps[v.id] = recent
	retired := v.retired
	m.mu.Unlock()
	// Failures count across the cluster (PLT-151). The node's own count is
	// the fallback while the database is unreachable.
	failures := len(recent)
	if n, err := m.Registry.RecordTrap(ctx, v.id, window); err != nil {
		m.logger().WarnContext(ctx, "Plug-in failure not recorded cluster-wide", "plugin", v.pluginID, "error", err)
	} else {
		failures = max(n, failures)
	}
	m.logger().WarnContext(ctx, "Plug-in execution failed", "plugin", v.pluginID, "version_id", v.id,
		"failures", failures, "error", cause)
	if failures < limit || retired {
		return
	}
	if _, err := m.Registry.SetEnabled(ctx, v.id, false, registry.DisabledAuto); err != nil {
		m.logger().ErrorContext(ctx, "Plug-in auto-disable failed", "plugin", v.pluginID, "error", err)
		return
	}
	m.logger().WarnContext(ctx, "Plug-in auto-disabled", "plugin", v.pluginID, "version_id", v.id, "failures", failures)
	m.mu.Lock()
	delete(m.traps, v.id)
	m.mu.Unlock()
	if err := m.Registry.ClearTraps(ctx, v.id); err != nil {
		m.logger().WarnContext(ctx, "Plug-in failure records not cleared", "plugin", v.pluginID, "error", err)
	}
	_ = m.Reconcile(ctx)
}

// Reconcile retires every loaded version that is no longer the enabled one;
// new versions are compiled on their first call (PLT-152).
func (m *Manager) Reconcile(ctx context.Context) error {
	enabled, err := m.Registry.EnabledVersions(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.enabled = enabled
	var retired []*version
	for pluginID, v := range m.versions {
		if enabled[pluginID] != v.id {
			v.retired = true
			delete(m.versions, pluginID)
			retired = append(retired, v)
		}
	}
	m.mu.Unlock()
	for _, v := range retired {
		m.logger().InfoContext(ctx, "Plug-in version retired", "plugin", v.pluginID, "version_id", v.id)
		go v.retire()
	}
	return nil
}

// Loaded reports the version row id this node runs for a plug-in, if any.
func (m *Manager) Loaded(pluginID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.versions[pluginID]
	if !ok {
		return "", false
	}
	return v.id, true
}

// Notify tells Watch that plugin.changed was committed on some node. The
// node's change-log tailer calls it (PLT-069, PLT-152). It never blocks.
func (m *Manager) Notify() {
	m.mu.Lock()
	if m.notify == nil {
		m.notify = make(chan struct{}, 1)
	}
	ch := m.notify
	m.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Watch reconciles after each Notify, and fully every resync as a safety
// net when the change-log tailer is down or misses a change. It returns when
// ctx ends.
func (m *Manager) Watch(ctx context.Context, resync time.Duration) error {
	m.mu.Lock()
	if m.notify == nil {
		m.notify = make(chan struct{}, 1)
	}
	notify := m.notify
	m.mu.Unlock()
	if err := m.Reconcile(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(resync)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-notify:
		case <-ticker.C:
		}
		if err := m.Reconcile(ctx); err != nil && ctx.Err() == nil {
			m.logger().WarnContext(ctx, "Plug-in reconcile failed", "error", err)
		}
	}
}

// Close retires every version and waits for in-flight calls.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	versions := m.versions
	m.versions = nil
	m.mu.Unlock()
	for _, v := range versions {
		v.retire()
	}
}
