package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"

	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	healthregistration "github.com/gpdl49/bonnyread/internal/platform/health/registration"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	metricsregistration "github.com/gpdl49/bonnyread/internal/platform/metrics/registration"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

type appModule struct {
	name     string
	register func(*registry.Registrar) error
}

func (m appModule) Name() string                         { return m.name }
func (m appModule) Register(r *registry.Registrar) error { return m.register(r) }

func (app *App) modules(config Config, cluster *metrics.Cluster) []registry.Module {
	movie, tv := app.includedKinds()
	return []registry.Module{
		app.workflowWorker(movie, tv),
		tv,
		app.notifications,
		healthregistration.New(
			func(timeout func(string, []byte) time.Duration) []health.Check {
				return app.healthChecks(config, timeout, app.tvHealthChecks(tv))
			},
			func() *health.Service { return app.observability.health },
		),
		app.housekeepingModule(),
		identity.NewModule(app.auditTransact, app.auditRetentionDays, app.credentials),
		appModule{"acquisition", func(r *registry.Registrar) error {
			return app.managed.RegisterIndexerJobs(r, app.movieSearch().PrepareFeed, app.tvSearch().PrepareFeed)
		}},
		movie,
		appModule{"acquisition_search_queue", func(r *registry.Registrar) error {
			return errors.Join(tv.RegisterResolve(r), app.managed.RegisterSearchQueue(r))
		}},
		appModule{"downloads", func(r *registry.Registrar) error {
			app.torrent.Register()
			return app.downloadWorkers().Register(r)
		}},
		app.managed.DefinitionModule(),
		refresh.NewModule(app.mappingService(), app.metadataRefreshJobs()),
		app.namingService(),
		app.profileService(),
		app.backups,
		appModule{"library", func(r *registry.Registrar) error {
			return errors.Join(
				librarylists.Register(r, app.importListService),
				scanning.Register(r, app.scanService),
			)
		}},
		app.requests,
		registry.NewScheduleModule(app.systemScheduleDefaults(config.ProfileDatabaseDefaults, tv.RecoverySchedule()),
			registry.BootSchedule{Prefix: "health:", Kind: health.RunKind, Reconcile: func(ctx context.Context) error {
				return app.observability.health.ReconcileSchedules(ctx, app.schedules())
			}},
			registry.ScheduleFamily{Prefix: "dlclient.poll:", Kind: (downloads.ClientPollArgs{}).Kind(), Reconcile: app.downloadWorkers().SyncPollSchedules},
			registry.ScheduleFamily{Prefix: "backlog:rule:", Kind: (managed.BacklogRuleArgs{}).Kind(), Reconcile: app.managed.ReconcileBacklogSchedules},
			registry.ScheduleFamily{Prefix: "rss:indexer:", Kind: (managed.IndexerRSSArgs{}).Kind(), Reconcile: app.managed.ReconcileRSSSchedules},
		),
		metricsregistration.New(metrics.Default, cluster),
	}
}
