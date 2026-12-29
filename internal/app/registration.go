package app

import (
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

type appModule struct {
	name     string
	register func(*registry.Registrar) error
}

func (m appModule) Name() string                         { return m.name }
func (m appModule) Register(r *registry.Registrar) error { return m.register(r) }

func (app *App) modules(config Config, cluster *metrics.Cluster) []registry.Module {
	unscheduled := registry.JobOptions{}
	return []registry.Module{
		appModule{"workflow", func(r *registry.Registrar) error {
			return registry.Job(r, &worker{app: app}, registry.JobOptions{
				Queues: []string{tvQueue, tvSeasonSearchQueue, extractQueue},
				Timeout: func(args []byte) time.Duration {
					return workflowTimeout((workArgs{}).Kind(), args)
				},
			})
		}},
		appModule{"tv", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &tvImportRecoveryWorker{app: app}, scheduledJob(tvImportRecoveryArgs{})),
				registry.Job(r, &tvPackWorker{app: app}, unscheduled),
				registry.Job(r, &tvPackImportWorker{app: app}, registry.JobOptions{
					Timeout: func(args []byte) time.Duration {
						return workflowTimeout((tvPackImportArgs{}).Kind(), args)
					},
				}),
			)
		}},
		appModule{"notifications", func(r *registry.Registrar) error {
			if err := registerNotificationEvents(r); err != nil {
				return err
			}
			routeOptions := registry.JobOptions{Queues: []string{notify.ScriptQueue}}
			return errors.Join(
				registry.Job(r, app.notifications.RouteWorker(), routeOptions),
				registry.Job(r, app.notifications.DeliverWorker(), unscheduled),
				registry.Job(r, app.notifications.AlertsWorker(), scheduledOptions(notify.AlertsKind)),
			)
		}},
		appModule{"health", func(r *registry.Registrar) error {
			if err := app.registerHealth(config, r); err != nil {
				return err
			}
			service := func() *health.Service { return app.observability.health }
			return errors.Join(
				registry.Job(r, health.RunWorker(service), scheduledOptions(health.RunKind)),
				registry.Job(r, health.PruneWorker(service), unscheduled),
			)
		}},
		appModule{"housekeeping", func(r *registry.Registrar) error {
			if err := app.registerHousekeepers(r, housekeeping.Retention{}); err != nil {
				return err
			}
			return errors.Join(
				registry.Job(r, app.housekeeping.ParentWorker(), scheduledOptions(housekeeping.ParentKind)),
				registry.Job(r, app.housekeeping.TaskWorker(), unscheduled),
			)
		}},
		appModule{"identity", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &auditPruneWorker{app: app}, scheduledJob(auditPruneArgs{})),
				registry.Job(r, &loginThrottlePruneWorker{app: app}, scheduledJob(loginThrottlePruneArgs{})),
			)
		}},
		appModule{"acquisition", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &indexerDispatchWorker{app: app}, scheduledJob(indexerDispatchArgs{})),
				registry.Job(r, &indexerRSSWorker{app: app}, scheduledJob(indexerRSSArgs{})),
				registry.Job(r, &indexerCapsWorker{app: app}, unscheduled),
				registry.Job(r, &indexerEvaluateWorker{app: app}, unscheduled),
				registry.Job(r, &indexerAutomaticWorker{app: app}, scheduledJob(indexerAutomaticArgs{})),
				registry.Job(r, &pendingResolveWorker{app: app}, unscheduled),
				registry.Job(r, &tvPendingResolveWorker{app: app}, unscheduled),
				registry.Job(r, &backlogRuleWorker{app: app}, scheduledJob(backlogRuleArgs{})),
				registry.Job(r, &searchQueueDispatchWorker{app: app}, scheduledJob(searchQueueDispatchArgs{})),
			)
		}},
		appModule{"downloads", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &downloadClientPollWorker{app: app}, scheduledJob(downloadClientPollArgs{})),
				registry.Job(r, &clientActionWorker{app: app}, unscheduled),
				registry.Job(r, &downloadOrphanWorker{app: app}, scheduledJob(downloadOrphanArgs{})),
			)
		}},
		appModule{"definition feeds", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &definitionsUpdateWorker{app: app}, scheduledJob(definitionsUpdateArgs{})),
				registry.Job(r, &definitionsFollowWorker{app: app}, scheduledJob(definitionsFollowArgs{})),
			)
		}},
		appModule{"metadata", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &mappingUpdateWorker{app: app}, scheduledJob(mappingUpdateArgs{})),
				registry.Job(r, &mappingsFollowWorker{app: app}, scheduledJob(mappingsFollowArgs{})),
				registry.Job(r, &metadataRefreshPlanWorker{app: app}, scheduledJob(metadataRefreshPlanArgs{})),
				registry.Job(r, &metadataRefreshWorker{app: app}, unscheduled),
			)
		}},
		appModule{"profiles", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &pcdSyncWorker{app: app}, unscheduled),
				registry.Job(r, &pcdPreviewWorker{app: app}, unscheduled),
				registry.Job(r, &pcdScheduleWorker{app: app}, scheduledJob(pcdScheduleArgs{})),
				registry.Job(r, &pcdDefaultsWorker{app: app}, scheduledJob(pcdDefaultsArgs{})),
				registry.Job(r, &pcdPublishWorker{app: app}, unscheduled),
				registry.Job(r, &pcdExtensionWorker{app: app}, unscheduled),
			)
		}},
		appModule{"backup", func(r *registry.Registrar) error {
			return registry.Job(r, &backupWorker{app: app}, scheduledJob(backupArgs{}))
		}},
		appModule{"library", func(r *registry.Registrar) error {
			return errors.Join(
				registry.Job(r, &importListSyncWorker{app: app}, scheduledJob(importListSyncArgs{})),
				registry.Job(r, &scanWorker{app: app}, scheduledJob(scanArgs{})),
			)
		}},
		appModule{"requests", func(r *registry.Registrar) error {
			return registry.Job(r, &requestFulfilWorker{app: app}, unscheduled)
		}},
		appModule{"schedules", func(r *registry.Registrar) error {
			for _, def := range app.systemScheduleDefaults(config.ProfileDatabaseDefaults) {
				if err := r.Schedule(def); err != nil {
					return err
				}
			}
			return errors.Join(
				r.BootScheduleFamily("health:", health.RunKind, app.healthSchedules),
				r.ScheduleFamily("dlclient.poll:", (downloadClientPollArgs{}).Kind(), app.syncDownloadClientPoll),
				r.ScheduleFamily("backlog:rule:", (backlogRuleArgs{}).Kind(), app.reconcileBacklogSchedules),
				r.ScheduleFamily("rss:indexer:", (indexerRSSArgs{}).Kind(), app.reconcileRSSSchedules),
			)
		}},
		appModule{"metrics", func(r *registry.Registrar) error {
			return errors.Join(
				r.Metrics(registry.ProcessMetrics, "process collectors", metrics.Default.Collector()),
				r.Metrics(registry.ClusterMetrics, "cluster gauges", cluster.Collector()),
			)
		}},
	}
}

func registerNotificationEvents(r *registry.Registrar) error {
	for _, events := range [][]contract.EventType{contract.Types, contract.StagedTypes()} {
		for _, event := range events {
			if err := r.Event(event); err != nil {
				return err
			}
		}
	}
	return nil
}
