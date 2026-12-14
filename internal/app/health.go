package app

import (
	"context"
	"os"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/metrics"
)

func (app *App) setupHealth(ctx context.Context, config Config) error {
	_ = ctx
	backupsDir := backup.BackupsDir(config.StateDir)
	backupConfigured := false
	if info, err := os.Stat(backupsDir); err == nil && info.IsDir() {
		backupConfigured = true
	}
	runner := &health.Runner{
		Store:  app.store,
		NodeID: app.server.InstanceID,
		Checks: make(map[string]health.Check),
	}
	deps := health.Deps{
		StateDir: config.StateDir, AdoptionRoots: config.AdoptionRoots,
		DownloadDir: config.DownloadDir, LibraryDir: config.LibraryDir,
		Downloader: app.downloader, BackupsDir: backupsDir, BackupExists: backupConfigured,
		QueueStats: func(ctx context.Context) (health.RiverStats, error) {
			return health.ReadRiverStats(ctx, app.store.State.DB, time.Now())
		},
	}
	app.health = health.NewService(runner, health.BuiltIn(deps))
	app.store.AfterCommit(func(ctx context.Context, eventType string) {
		app.health.OnEvent(ctx, eventType)
	})
	return nil
}

func (app *App) healthPeriodic() []*river.PeriodicJob {
	if app.health == nil {
		return nil
	}
	return app.health.PeriodicJobs()
}

func (app *App) AuthorizeMetrics(ctx context.Context, token string) error {
	return app.authorize(ctx, token, "metrics:read")
}

func (app *App) AuthorizeHealth(ctx context.Context, token string) error {
	return app.authorize(ctx, token, "system:read:health")
}

func (app *App) authorize(ctx context.Context, token string, permission string) error {
	ok, err := app.Authenticate(ctx, token)
	if err != nil {
		return err
	}
	if !ok {
		return metrics.AuthDenied(401, "unauthenticated", "A valid session is required.")
	}
	if !app.ownerPermissions[permission] {
		return metrics.AuthDenied(403, "forbidden", "This action is not permitted.")
	}
	return nil
}

func (app *App) ListHealthIssues(ctx context.Context) ([]health.IssueView, error) {
	if app.health == nil {
		return nil, nil
	}
	return app.health.ListActive(ctx)
}

func (app *App) ClusterMetrics(ctx context.Context) (string, error) {
	collector := metrics.ClusterSource{Catalog: app.store.Catalog}
	return collector.Snapshot(ctx)
}