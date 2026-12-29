package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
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

// pluginService is the WASM plug-in host of this node (PLT-139 to PLT-152).
type pluginService struct {
	host     *plugins.Host
	registry *registry.Registry
	manager  *manager.Manager
	stop     context.CancelFunc
	done     chan struct{}
}

func (app *App) setupPlugins(config Config) error {
	policy, err := trust.ParsePolicy(config.PluginsAllow)
	if err != nil {
		return err
	}
	if config.PluginMaxMemoryMiB > 256 {
		return errors.New("plug-in memory cap must be at most 256 MiB")
	}
	host, err := plugins.NewHost(app.stateDir)
	if err != nil {
		return err
	}
	reg := &registry.Registry{Store: app.store, Policy: policy}
	reg.Validate = func(ctx context.Context, wasm []byte, _ bundle.Manifest) error {
		p, err := host.Load(ctx, wasm, plugins.Config{})
		if err != nil {
			return err
		}
		return p.Close(context.WithoutCancel(ctx))
	}
	app.plugins = &pluginService{
		host:     host,
		registry: reg,
		manager: &manager.Manager{
			Host: host, Registry: reg, MaxMemoryMiB: config.PluginMaxMemoryMiB,
			Services: manager.Services{Cache: plugins.NewNodeCache(0), Outbound: app.pluginOutbound, ParseRelease: app.pluginParseRelease},
			// Plug-in rate keys are named plugin:<owner>:<id> and used only
			// here, so this limiter's in-memory state is not shared.
			RateLimiter: ratelimit.New(app.store.State.DB),
		},
	}
	return nil
}

func (app *App) pluginHealthChecks() []health.Check {
	if app.plugins == nil {
		return nil
	}
	return []health.Check{
		manager.CacheCheck{StateDir: app.stateDir},
		manager.DisabledCheck{Registry: app.plugins.registry},
	}
}

// pluginOutbound resolves a plug-in configuration's egress (the default
// egress unless the area selected one) and challenge solver (PLT-121,
// PLT-123), as for indexers.
func (app *App) pluginOutbound(ctx context.Context, cfg manager.ConfigRef) (*httpx.Proxy, *httpx.Solver, error) {
	proxy, egress, err := settings.Proxy(ctx, app.store.Catalog, cfg.ProxyID)
	if err != nil || cfg.SolverID == nil {
		return proxy, nil, err
	}
	row, err := app.store.Catalog.Solver.Get(ctx, *cfg.SolverID)
	if err != nil {
		return nil, nil, err
	}
	solver, err := httpx.NewSolver(settings.Solver(row), proxy, egress, settings.ClearanceStore{DB: app.store.State.DB, Node: app.nodeID})
	return proxy, solver, err
}

// pluginChanges wakes the plug-in watcher when the change-log tailer reads
// plugin.changed from any node (PLT-152).
func (app *App) pluginChanges(rows []store.ChangeRow) {
	if app.plugins == nil {
		return
	}
	for _, row := range rows {
		if row.Topic == registry.EventTopic && row.Type == registry.EventChanged {
			app.plugins.manager.Notify()
			return
		}
	}
}

// startPlugins follows plugin.changed from every node until stopPlugins.
func (app *App) startPlugins(ctx context.Context) {
	p := app.plugins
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

func (app *App) stopPlugins() {
	if p := app.plugins; p != nil && p.stop != nil {
		p.stop()
		<-p.done
		p.stop = nil
	}
}

func (app *App) closePlugins() {
	if p := app.plugins; p != nil {
		app.stopPlugins()
		p.manager.Close()
		_ = p.host.Close(context.Background())
	}
}

// pluginParseRelease implements the parse_release wire selection.
func (app *App) pluginParseRelease(kind, title string) (any, error) {
	switch kind {
	case "tv", "":
		release, err := app.releaseParser.ParseTV(title)
		if err != nil {
			return nil, err
		}
		return release, nil
	case "movie":
		release, err := app.releaseParser.ParseMovie(title)
		if err != nil {
			return nil, err
		}
		return release, nil
	default:
		return nil, errors.New("kind must be tv or movie")
	}
}
