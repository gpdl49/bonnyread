package app

import (
	"context"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	dto "github.com/prometheus/client_model/go"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

var (
	_ httpapi.HealthBackend         = (*App)(nil)
	_ httpapi.ClusterMetricsBackend = (*App)(nil)
)

// observability binds the health service and cluster metrics at composition.
type observability struct {
	health  *health.Service
	cluster *metrics.Cluster
}

// healthChecks contributes the built-in checks in their existing order.
func (app *App) healthChecks(config Config, timeout func(string, []byte) time.Duration, kindChecks []health.Check) []health.Check {
	metrics.Secrets.Add(config.IndexerKey, config.NZBFastKey, config.RadarrPreview.Key, config.SonarrPreview.Key)
	roots := []health.Root{{Name: "download", Path: app.downloadDir, Writable: true}}
	listRoots := func(ctx context.Context) ([]health.Root, error) {
		rows, err := app.store.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]health.Root, 0, len(rows))
		for _, row := range rows {
			out = append(out, health.Root{Name: "root_folder:" + row.ID, Path: row.Path, Writable: !row.ReadOnly})
		}
		return out, nil
	}
	if app.networkHealth == nil {
		app.networkHealth = health.NewNetworkCheck(app.clock)
		app.networkHealth.ClientDisconnected = app.clientSnapshots.TorrentDisconnected
	}
	checks := []health.Check{
		app.networkHealth,
		downloads.HealthCheck{Store: app.store, UnresolvedAfter: config.DownloadUnresolvedAfter, Now: app.clock,
			NZBFastOrigin: config.NZBFastOrigin,
			LegacyIndexerRoute: func(ctx context.Context) string {
				target, _ := app.managed.LegacyIndexer().ProbeTarget(ctx)
				return target.Route()
			},
			ClientDegraded: func() (bool, bool) {
				return app.clientSnapshots.Degraded(torrenttransport.NZBFastClientID),
					app.clientSnapshots.Degraded(torrenttransport.MovieClientID)
			}},
		health.StateCheck{Dir: config.StateDir, DB: app.store.State.DB},
		health.RootsCheck{Roots: roots, List: listRoots},
		libraryroots.HealthCheck{Catalog: app.store.Catalog},
		health.JobsCheck{DB: app.store.State.DB, Timeout: timeout},
		health.CredentialExpiryCheck{List: app.credentials.ExpiringServiceKeys},
		app.managed.IndexerHealth(),
		app.managed.IRCHealth(),
		upstreamsCheck{app: app},
		app.managed.DefinitionHealth(),
		mappings.HealthCheck{Catalog: app.store.Catalog},
		scanning.HealthCheck{Store: app.store},
		sources.SourceCheck{Resolver: app.Credentials, Sources: app.metadataSources, Now: app.clock},
		app.federation.OIDCHealthCheck(),
		sources.TermsCheck{Repository: metadatarepo.New(app.store), Resolver: app.Credentials},
	}
	checks = append(checks, kindChecks...)
	checks = append(checks,
		health.EventLogLagCheck{Read: app.store.ChangeLogLag},
		node.MixedVersionsCheck{DB: app.store.State.DB},
		node.ToolMissingCheck{DB: app.store.State.DB, Extra: app.probeWaitingImports},
	)
	checks = append(checks, health.PlatformChecks(health.PlatformOptions{
		DB: app.store.State.DB, Postgres: app.store.IsPostgres(), Download: app.downloadDir,
		Staging:   filepath.Join(app.downloadDir, extract.StagingDirName),
		ListRoots: listRoots, Subscribed: app.store.ListenerSubscribed, ExternalBackup: func(ctx context.Context) (bool, error) {
			return backupservice.ExternalBackupAcknowledged(ctx, app.store)
		},
		BackupKind: (backupservice.Args{}).Kind(), IntegrityFailed: app.integrity.Failed(),
	})...)
	checks = append(checks, app.plugins.HealthChecks()...)
	if app.notifications != nil {
		checks = append(checks, notify.ScriptCheck{Service: app.notifications})
	}
	if prober, ok := app.downloader.(interface {
		CheckVersionCompatibility(context.Context) (string, error)
	}); ok {
		checks = append(checks, nzbfastDownloadHealthCheck{
			compatibility: prober.CheckVersionCompatibility,
			DownloadClientCheck: health.DownloadClientCheck{
				Name: "nzbfast",
				Settings: func(ctx context.Context) error {
					return app.downloader.Verify(ctx, app.downloadDir)
				},
			},
		})
	}
	if config.BackupMaxAge > 0 && !app.store.IsPostgres() {
		dir := config.BackupDir
		if dir == "" {
			dir = backup.BackupsDir(config.StateDir)
		}
		checks = append(checks, backupservice.AgeCheck{BackupCheck: health.BackupCheck{Dir: dir, MaxAge: config.BackupMaxAge}})
	}
	return checks
}

func (app *App) setupHealth(config Config, reg *registry.Registrar, cluster *metrics.Cluster) error {
	nodeID := config.NodeID
	if nodeID == "" {
		nodeID = "local"
	}
	service, err := health.NewService(app.store, reg.HealthChecks(), health.Options{NodeID: nodeID, Scrub: metrics.Secrets.String})
	if err != nil {
		return err
	}
	cluster.Checks = service.CheckIDs()
	app.observability = &observability{health: service, cluster: cluster}
	return nil
}

// nzbfastDownloadHealthCheck adds the instance-wide version warning to the
// existing download client check, including when settings drift is also reported.
type nzbfastDownloadHealthCheck struct {
	health.DownloadClientCheck
	compatibility func(context.Context) (string, error)
}

func (check nzbfastDownloadHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	var warning string
	check.Probe = func(ctx context.Context) error {
		var err error
		warning, err = check.compatibility(ctx)
		return err
	}
	issues, err := check.DownloadClientCheck.Run(ctx)
	if err == nil && warning != "" {
		issues = append(issues, health.Issue{
			Code: "downloads.client_version_untested", Severity: health.SeverityWarning, Subject: "nzbfast",
			Args: map[string]any{"client": "nzbfast", "message": warning},
		})
	}
	return issues, err
}

func (app *App) ListHealthIssues(ctx context.Context) (gen.HealthIssueList, error) {
	if app.observability == nil {
		return httpapi.ListHealthIssues(ctx, nil)
	}
	return httpapi.ListHealthIssues(ctx, app.observability.health.ListActive)
}

func (app *App) ClusterMetrics(ctx context.Context) ([]*dto.MetricFamily, error) {
	if app.observability == nil {
		return nil, nil
	}
	return app.observability.cluster.Gather(ctx)
}

func (app *App) tvHealthChecks(module *tv.Module) []health.Check {
	return module.HealthChecks(inspectTVRoot, func() tv.UsenetObserver { return app.downloader }, func() string { return app.downloadDir })
}
