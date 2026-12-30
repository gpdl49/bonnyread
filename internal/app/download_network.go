package app

import (
	"context"
	"crypto/x509"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

func (app *App) indexerProbeTarget(ctx context.Context, row *ent.Indexer) (httpx.ProbeTarget, string, bool) {
	proxy, route, err := settings.Proxy(ctx, app.store.Catalog, settings.Trackers(), row.ProxyID)
	if err != nil {
		return httpx.ProbeTarget{}, "", false
	}
	target, ok := httpx.NewProbeTarget(row.BaseURL, httpx.Policy{
		Class: httpx.AdminConfigured, Proxy: proxy, EnvironmentProxy: proxy == nil && row.SolverID == nil,
	}, route)
	if ok {
		route = target.Route()
	}
	return target, route, ok
}

func (app *App) downloadNetwork(ctx context.Context, row *ent.Download, demand health.ProbeDemand) health.NetworkStatus {
	if app.networkHealth == nil {
		return health.NetworkStatus{}
	}
	id := managed.ManagedResultIndexer(row.ReleaseID)
	if row.IndexerID != nil {
		id = *row.IndexerID
	}
	route := "direct"
	switch {
	case id != "":
		if indexer, err := app.store.Catalog.Indexer.Get(ctx, id); err == nil {
			_, route, _ = app.indexerProbeTarget(ctx, indexer)
		}
	case app.managed != nil:
		if target, ok := app.managed.LegacyIndexer().ProbeTarget(ctx); ok {
			route = target.Route()
		}
	}
	if route == "" {
		return health.NetworkStatus{}
	}
	if demand != health.NetworkCached {
		return app.networkHealth.Observe(ctx, route, demand, app.networkProbeTargets)
	}
	return app.networkHealth.Cached(route)
}

func (app *App) networkProbeTargets(ctx context.Context) []httpx.ProbeTarget {
	var targets, deferred []httpx.ProbeTarget
	add := func(target httpx.ProbeTarget, ok bool) {
		if ok {
			targets = append(targets, target)
		}
	}
	addPrioritized := func(target httpx.ProbeTarget, ok, ready bool) {
		if ok && !ready {
			deferred = append(deferred, target)
			return
		}
		add(target, ok)
	}

	db := app.store.Catalog
	rows, _ := db.Indexer.Query().Where(indexer.Or(indexer.EnableInteractiveSearchEQ(true),
		indexer.EnableAutoSearchEQ(true), indexer.EnableRssEQ(true))).WithState().Order(ent.Asc(indexer.FieldID)).All(ctx)
	now := app.clock()
	for _, row := range rows {
		target, _, ok := app.indexerProbeTarget(ctx, row)
		addPrioritized(target, ok, indexerAvailableForProbe(row, now))
	}
	if app.managed != nil {
		add(app.managed.LegacyIndexer().ProbeTarget(ctx))
	}
	if app.metadataSources != nil {
		if client := app.metadataSources.TMDb(); client != nil {
			wait, _, _ := app.metadataSources.Gate(tmdb.SourceID).CoolingDown(ctx)
			target, ok := client.ProbeTarget(ctx)
			addPrioritized(target, ok, wait == 0)
		}
		if client := app.metadataSources.TVDB(); client != nil {
			wait, _, _ := app.metadataSources.Gate(tvdb.SourceID).CoolingDown(ctx)
			target, ok := client.ProbeTarget(ctx)
			addPrioritized(target, ok, wait == 0)
		}
	}
	notifications, _ := db.NotificationTarget.Query().Where(notificationtarget.EnabledEQ(true),
		notificationtarget.ImplNotIn(notificationtarget.ImplScript, notificationtarget.ImplEmail)).All(ctx)
	for _, row := range notifications {
		proxy, route, err := settings.Proxy(ctx, db, settings.Notifications(), row.ProxyID)
		if err != nil {
			continue
		}
		endpoints := row.Urls
		if len(endpoints) == 0 {
			if endpoint := notify.DefaultMessageURL(row.Impl); endpoint != "" {
				endpoints = []string{endpoint}
			}
		}
		for _, endpoint := range endpoints {
			add(httpx.NewProbeTarget(endpoint, httpx.Policy{Class: httpx.AdminConfigured, Proxy: proxy, EnvironmentProxy: proxy == nil}, route))
		}
	}
	proxy, route, err := settings.Proxy(ctx, db, settings.SignIn(), nil)
	if err == nil {
		providers, _ := db.OIDCProvider.Query().All(ctx)
		for _, provider := range providers {
			policy := httpx.Policy{Class: httpx.AdminConfigured, Proxy: proxy, EnvironmentProxy: proxy == nil}
			if provider.CaCertificates != "" {
				policy.RootCAs = x509.NewCertPool()
				if !policy.RootCAs.AppendCertsFromPEM([]byte(provider.CaCertificates)) {
					continue
				}
			}
			add(httpx.NewProbeTarget(provider.Issuer, policy, route))
		}
	}
	return append(targets, deferred...)
}

func indexerAvailableForProbe(row *ent.Indexer, now time.Time) bool {
	state := row.Edges.State
	if state == nil {
		return true
	}
	if state.CooldownMs > now.UnixMilli() {
		return false
	}
	return ((row.EnableInteractiveSearch || row.EnableAutoSearch) && !managed.IndexerFacetBlocked(state.Facets["search"], now)) ||
		(row.EnableRss && !managed.IndexerFacetBlocked(state.Facets["rss"], now))
}

// A native NZBFast failure still ends the download. Preserve previously
// observed outage evidence in the history without changing its phase detail.
func (app *App) usenetOutage(ctx context.Context, row *ent.Download, detail string) health.NetworkStatus {
	if row.TorrentTarget != "" {
		return health.NetworkStatus{}
	}
	demand := health.NetworkCached
	switch detail {
	case "native_retry_pending":
		demand = health.NetworkClock
	case "native_failed":
		demand = health.NetworkAction
	}
	return app.downloadNetwork(ctx, row, demand)
}

func rememberUsenetOutage(ctx context.Context, tx *store.Tx, row *ent.Download, status health.NetworkStatus) error {
	if !status.Degraded() {
		return nil
	}
	return downloads.RememberNetworkOutage(ctx, tx, row.ID, status.Reason)
}

func blocklistNativeFailure(ctx context.Context, tx *store.Tx, id, detail string) (bool, error) {
	if detail != "native_failed" {
		return true, nil
	}
	degraded, err := downloads.HadNetworkOutage(ctx, tx.Catalog, id)
	return !degraded, err
}

func (app *App) downloadDegraded(ctx context.Context, row *ent.Download) bool {
	client := torrenttransport.NZBFastClientID
	if row.TorrentTarget != "" {
		client = torrenttransport.MovieClientID
	}
	return app.clientSnapshots.Degraded(client) || app.downloadNetwork(ctx, row, health.NetworkAction).Degraded()
}
