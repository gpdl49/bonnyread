package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/manager"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// pluginResync bounds how stale a node's view of enabled plug-ins can get if
// it misses a plugin.changed event (PLT-152).
const pluginResync = time.Minute

// Service is the WASM plug-in host of this node (PLT-139 to PLT-152).
type Service struct {
	stateDir string
	host     *plugins.Host
	registry *registry.Registry
	manager  *manager.Manager
	stop     context.CancelFunc
	done     chan struct{}
}

func New(db *store.Store, stateDir, allow string, maxMemoryMiB uint32, outbound func(context.Context, bundle.Kind, manager.ConfigRef) (*httpx.Proxy, *httpx.Solver, string, error), parseRelease func(string, string) (any, error)) (*Service, error) {
	policy, err := trust.ParsePolicy(allow)
	if err != nil {
		return nil, err
	}
	if maxMemoryMiB > 256 {
		return nil, errors.New("plug-in memory cap must be at most 256 MiB")
	}
	host, err := plugins.NewHost(stateDir)
	if err != nil {
		return nil, err
	}
	reg := &registry.Registry{Store: db, Policy: policy}
	reg.Validate = func(ctx context.Context, wasm []byte, _ bundle.Manifest) error {
		p, err := host.Load(ctx, wasm, plugins.Config{})
		if err != nil {
			return err
		}
		return p.Close(context.WithoutCancel(ctx))
	}
	return &Service{
		stateDir: stateDir,
		host:     host,
		registry: reg,
		manager: &manager.Manager{
			Host: host, Registry: reg, MaxMemoryMiB: maxMemoryMiB,
			Services: manager.Services{Cache: plugins.NewNodeCache(0), Outbound: outbound, ParseRelease: parseRelease},
			// Plug-in rate keys are named plugin:<owner>:<id> and used only
			// here, so this limiter's in-memory state is not shared.
			RateLimiter: ratelimit.New(db.State.DB),
		},
	}, nil
}

func (p *Service) HealthChecks() []health.Check {
	if p == nil {
		return nil
	}
	return []health.Check{
		manager.CacheCheck{StateDir: p.stateDir},
		manager.DisabledCheck{Registry: p.registry},
	}
}

// OnChanges wakes the plug-in watcher when the change-log tailer reads
// plugin.changed from any node (PLT-152).
func (p *Service) OnChanges(rows []store.ChangeRow) {
	if p == nil {
		return
	}
	for _, row := range rows {
		if row.Topic == registry.EventTopic && row.Type == registry.EventChanged {
			p.manager.Notify()
			return
		}
	}
}

// Start follows plugin.changed from every node until Stop.
func (p *Service) Start(ctx context.Context) {
	if p == nil || p.stop != nil {
		return
	}
	ctx, p.stop = context.WithCancel(ctx)
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		if err := p.manager.Watch(ctx, pluginResync); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "Plug-in watcher stopped", "error", err)
		}
	}()
}

func (p *Service) Stop() {
	if p != nil && p.stop != nil {
		p.stop()
		<-p.done
		p.stop = nil
	}
}

func (p *Service) Close() {
	if p != nil {
		p.Stop()
		p.manager.Close()
		_ = p.host.Close(context.Background())
	}
}
