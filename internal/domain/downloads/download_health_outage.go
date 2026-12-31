package downloads

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

type downloadOutage struct {
	usenet, torrent bool
	routes          map[string]bool
	nzbfastRoute    string
	trackerRoutes   map[string]string
}

func (outage downloadOutage) blocksWorkflow(row *ent.Download, usenet bool) bool {
	if row.Detail == DetailClientTargetChanged {
		return false
	}
	// Extraction, local import and processing continue without a download
	// client. An already observed import block has its own actionable cause.
	switch row.Phase {
	case download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDuplicateHeld:
		if usenet && outage.usenet || !usenet && outage.torrent {
			return true
		}
		switch row.Detail {
		case "nzb_fetch_unavailable", "torrent_fetch_unavailable":
			return outage.routes[outage.trackerRoutes[row.ID]]
		case "client_observation_unavailable":
			return usenet && outage.routes[outage.nzbfastRoute]
		}
		return false
	case download.PhaseImportBlocked:
		return row.Detail == "client_observation_unavailable" && (outage.usenet || outage.routes[outage.nzbfastRoute])
	default:
		return false
	}
}

func (outage downloadOutage) blocksCleanup(row *ent.Download, usenet bool) bool {
	if usenet {
		return outage.usenet || outage.routes[outage.nzbfastRoute]
	}
	return outage.torrent || removalNeedsNetworkHealth(row) && outage.routes[outage.trackerRoutes[row.ID]]
}

// The health job reads cached outage issues and resolves configured routes
// once per batch. It never probes the routes or the clients.
func (c HealthCheck) readOutageRoutes(ctx context.Context, outage *downloadOutage, rows []*ent.Download) error {
	if len(outage.routes) == 0 || len(rows) == 0 {
		return nil
	}
	if c.NZBFastOrigin != "" {
		proxy, route, err := settings.Proxy(ctx, c.Store.Catalog, settings.DownloadClients(), nil)
		if err != nil {
			return err
		}
		outage.nzbfastRoute = configuredHealthRoute(c.NZBFastOrigin, proxy, route, true)
	}
	routes, err := c.trackerHealthRoutes(ctx, rows)
	outage.trackerRoutes = routes
	return err
}

func configuredHealthRoute(origin string, proxy *httpx.Proxy, route string, environment bool) string {
	target, ok := httpx.NewProbeTarget(origin, httpx.Policy{
		Class: httpx.AdminConfigured, Proxy: proxy, EnvironmentProxy: proxy == nil && environment,
	}, route)
	if !ok {
		return ""
	}
	return target.Route()
}

func (c HealthCheck) trackerHealthRoutes(ctx context.Context, rows []*ent.Download) (map[string]string, error) {
	byDownload := make(map[string]string)
	indexerIDs := make(map[string]bool)
	for _, row := range rows {
		if row.Detail != "nzb_fetch_unavailable" && row.Detail != "torrent_fetch_unavailable" && (row.TorrentTarget == "" || row.Removal == nil || !removalNeedsNetworkHealth(row)) {
			continue
		}
		id := managed.ManagedResultIndexer(row.ReleaseID)
		if row.IndexerID != nil {
			id = *row.IndexerID
		}
		byDownload[row.ID] = id
		if id != "" {
			indexerIDs[id] = true
		}
	}
	if len(byDownload) == 0 {
		return nil, nil
	}
	byIndexer := make(map[string]string)
	if c.LegacyIndexerRoute != nil {
		byIndexer[""] = c.LegacyIndexerRoute(ctx)
	}
	if len(indexerIDs) != 0 {
		catalog := c.Store.Catalog
		ids := make([]string, 0, len(indexerIDs))
		for id := range indexerIDs {
			ids = append(ids, id)
		}
		indexers, err := catalog.Indexer.Query().Where(indexer.IDIn(ids...)).
			Select(indexer.FieldID, indexer.FieldBaseURL, indexer.FieldProxyID, indexer.FieldSolverID).All(ctx)
		if err != nil {
			return nil, err
		}
		defaultProxy, defaultRoute, err := settings.Proxy(ctx, catalog, settings.Trackers(), nil)
		if err != nil {
			return nil, err
		}
		var proxyIDs []string
		for _, row := range indexers {
			if row.ProxyID != nil {
				proxyIDs = append(proxyIDs, *row.ProxyID)
			}
		}
		proxyRoutes := make(map[string]string)
		if len(proxyIDs) != 0 {
			proxies, err := catalog.EgressProxy.Query().Where(egressproxy.IDIn(proxyIDs...)).
				Select(egressproxy.FieldID, egressproxy.FieldVersion).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, proxy := range proxies {
				proxyRoutes[proxy.ID] = fmt.Sprintf("%s:%d", proxy.ID, proxy.Version)
			}
		}
		for _, row := range indexers {
			proxy, route := defaultProxy, defaultRoute
			if row.ProxyID != nil {
				route = proxyRoutes[*row.ProxyID]
				if route == "" {
					continue
				}
				// Route discovery needs only to know that an explicit
				// proxy is used. It does not dial or read its credentials.
				proxy = &httpx.Proxy{}
			}
			byIndexer[row.ID] = configuredHealthRoute(row.BaseURL, proxy, route, row.SolverID == nil)
		}
	}
	for id, indexerID := range byDownload {
		byDownload[id] = byIndexer[indexerID]
	}
	return byDownload, nil
}
