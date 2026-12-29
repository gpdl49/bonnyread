package app

import (
	"context"
	"encoding/json"
	"strconv"
	"sync/atomic"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

var (
	_ httpapi.HealthBackend         = (*App)(nil)
	_ httpapi.ClusterMetricsBackend = (*App)(nil)
)

// triggerPoll is how often the health service reads new durable events.
// The 5-second trigger debounce dominates the delay a check sees.
const triggerPoll = time.Second

// observability holds the health checks, the cluster gauge cache and the
// trigger watcher's lifecycle.
type observability struct {
	health  *health.Service
	cluster *metrics.Cluster
	stop    context.CancelFunc
	done    chan struct{}
}

// registerHealth contributes the built-in checks in their existing order.
func (app *App) registerHealth(config Config, reg *registry.Registrar) error {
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
	checks := []health.Check{
		health.StateCheck{Dir: config.StateDir, DB: app.store.State.DB},
		health.RootsCheck{Roots: roots, List: listRoots},
		health.JobsCheck{DB: app.store.State.DB, Timeout: reg.JobTimeout},
		health.CredentialExpiryCheck{List: app.expiringServiceKeys},
		indexerHealthCheck{app: app},
		ircHealthCheck{app: app},
		upstreamsCheck{app: app},
		definitionHealthCheck{app: app},
		mappingHealthCheck{app: app},
		libraryScanCheck{app: app},
		metadataSourceCheck{app: app},
		oidcHealthCheck{app: app},
		metadataTermsCheck{app: app},
		tvRootCheck{app: app, logged: new(atomic.Value)},
		tvClientCheck{app: app},
		eventLogLagCheck{app: app},
		node.MixedVersionsCheck{DB: app.store.State.DB},
		node.ToolMissingCheck{DB: app.store.State.DB, Extra: app.probeWaitingImports},
	}
	checks = append(checks, app.platformChecks(config, listRoots)...)
	checks = append(checks, app.pluginHealthChecks()...)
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
		checks = append(checks, backupAgeCheck{health.BackupCheck{Dir: dir, MaxAge: config.BackupMaxAge}})
	}
	for _, check := range checks {
		if err := reg.Health(check); err != nil {
			return err
		}
	}
	return nil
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

func (app *App) clusterMetrics() *metrics.Cluster {
	return &metrics.Cluster{
		Queues: []string{river.QueueDefault, tvQueue, ioQueue},
		Load: func(ctx context.Context) (metrics.Snapshot, error) {
			snapshot, err := metrics.LoadSnapshot(ctx, app.store.Catalog, app.store.State.DB, time.Now())
			if err != nil {
				return snapshot, err
			}
			snapshot.Budgets, err = app.indexerBudgets(ctx)
			return snapshot, err
		},
	}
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

// platformChecks are the PLT-094 checks that depend on the database dialect.
func (app *App) platformChecks(config Config, listRoots func(context.Context) ([]health.Root, error)) []health.Check {
	// No extraction staging directory is configurable yet (ARC-058).
	checks := []health.Check{health.ColocationCheck{List: listRoots, Download: app.downloadDir}}
	if app.store.IsPostgres() {
		return append(checks,
			health.ClockSkewCheck{DB: app.store.State.DB},
			health.ListenerCheck{Subscribed: app.store.ListenerSubscribed, Since: time.Now()},
			health.ExternalBackupCheck{Acknowledged: app.externalBackupAcknowledged},
		)
	}
	return append(checks,
		health.ScheduledBackupCheck{DB: app.store.State.DB, Kind: (backupArgs{}).Kind()},
		health.IntegrityCheck{Failed: app.integrity.Failed(), Database: storage.DatabaseName},
	)
}

// startHealth runs the trigger watcher until stopHealth or ctx ends.
func (app *App) startHealth(ctx context.Context) {
	obs := app.observability
	if obs == nil || obs.stop != nil {
		return
	}
	ctx, obs.stop = context.WithCancel(ctx)
	obs.done = make(chan struct{})
	go func() {
		defer close(obs.done)
		_ = obs.health.WatchEvents(ctx, triggerPoll)
	}()
}

func (app *App) stopHealth() {
	if obs := app.observability; obs != nil && obs.stop != nil {
		obs.stop()
		<-obs.done
	}
}

func (app *App) ListHealthIssues(ctx context.Context) (gen.HealthIssueList, error) {
	list := gen.HealthIssueList{Issues: []gen.HealthIssue{}}
	if app.observability == nil {
		return list, nil
	}
	rows, err := app.observability.health.ListActive(ctx)
	if err != nil {
		return list, err
	}
	for _, row := range rows {
		issue := gen.HealthIssue{
			Id: strconv.Itoa(row.ID), CheckId: row.CheckID, Code: row.Code, Subject: row.Subject,
			Severity: gen.HealthSeverity(row.Severity), Args: map[string]any{},
			FirstSeen: row.FirstSeen.UTC(), LastSeen: row.LastSeen.UTC(),
		}
		if row.NodeID != "" {
			issue.NodeId = &row.NodeID
		}
		if row.DocsURL != "" {
			issue.DocsUrl = &row.DocsURL
		}
		if len(row.Args) > 0 {
			if err := json.Unmarshal(row.Args, &issue.Args); err != nil {
				return list, err
			}
		}
		list.Issues = append(list.Issues, issue)
	}
	return list, nil
}

func (app *App) ClusterMetrics(ctx context.Context) ([]*dto.MetricFamily, error) {
	if app.observability == nil {
		return nil, nil
	}
	return app.observability.cluster.Gather(ctx)
}
