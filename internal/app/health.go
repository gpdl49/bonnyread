package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/metrics"
)

var (
	_ httpapi.Authorizer            = (*App)(nil)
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

// setupHealth registers the redaction set, the built-in checks, their
// workers and schedules. It runs after the queue is configured.
func (app *App) setupHealth(config Config, workers *river.Workers) error {
	metrics.Secrets.Add(config.IndexerKey, config.NZBFastKey, config.RadarrPreview.Key, config.SonarrPreview.Key)
	nodeID := config.NodeID
	if nodeID == "" {
		nodeID = "local"
	}
	roots := []health.Root{
		{Name: "download", Path: app.downloadDir, Writable: true},
		{Name: "library", Path: app.libraryDir, Writable: true},
	}
	for _, root := range config.AdoptionRoots {
		roots = append(roots, health.Root{Name: "adoption:" + root, Path: root})
	}
	checks := []health.Check{
		health.StateCheck{Dir: config.StateDir, DB: app.store.State.DB},
		health.RootsCheck{Roots: roots},
		health.JobsCheck{DB: app.store.State.DB},
	}
	if prober, ok := app.downloader.(interface{ CheckVersion(context.Context) error }); ok {
		checks = append(checks, health.DownloadClientCheck{
			Name: "nzbfast", Probe: prober.CheckVersion,
			Settings: func(ctx context.Context) error { return app.downloader.Verify(ctx, app.downloadDir) },
		})
	}
	if config.BackupMaxAge > 0 {
		dir := config.BackupDir
		if dir == "" {
			dir = backup.BackupsDir(config.StateDir)
		}
		checks = append(checks, health.BackupCheck{Dir: dir, MaxAge: config.BackupMaxAge})
	}
	service, err := health.NewService(app.store, checks, health.Options{NodeID: nodeID, Scrub: metrics.Secrets.String})
	if err != nil {
		return err
	}
	service.RegisterWorkers(workers)
	app.observability = &observability{
		health: service,
		cluster: &metrics.Cluster{
			Checks: service.CheckIDs(), Queues: []string{river.QueueDefault},
			Load: func(ctx context.Context) (metrics.Snapshot, error) {
				return metrics.LoadSnapshot(ctx, app.store.Catalog, app.store.State.DB, time.Now())
			},
		},
	}
	return nil
}

// scheduleHealth adds the periodic health jobs to the configured queue.
func (app *App) scheduleHealth() {
	if app.observability != nil {
		app.store.Queue.PeriodicJobs().AddMany(app.observability.health.PeriodicJobs())
	}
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

// Authorize is the authorisation entry point (IAM-060). First-live has one
// principal, the Owner, who holds every permission (IAM-072), so any
// authenticated session passes. API keys (package H) add their credential
// kind here and intersect the key's permission list (IAM-054).
func (app *App) Authorize(_ context.Context, credential httpapi.Credential, permission string) error {
	if permission == "" {
		return errors.New("authorize: empty permission")
	}
	switch credential.Kind {
	case httpapi.CredentialSession:
		return nil
	default:
		return problem(401, "unauthenticated", "A valid credential is required.")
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
