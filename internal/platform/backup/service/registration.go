package service

import (
	"context"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

func (*Service) Name() string { return "backup" }

func (service *Service) Register(r *registry.Registrar) error {
	kind := schedule.KindOf(Args{})
	return registry.Job(r, &backupWorker{service: service}, registry.JobOptions{Schedule: &kind})
}

func (service *Service) Schedule() schedule.Def { return ScheduleDef(service.config.interval) }

// ScheduleDef runs scheduled backups on the UTC cadence boundaries
// that name their archives (backup.BackupSlot, aligned to Monday 00:00
// UTC). Cadences cron can express keep that alignment; others run every
// interval from boot.
func ScheduleDef(every time.Duration) schedule.Def {
	def := schedule.Def{Key: "system:backup", Kind: Args{}.Kind(), Args: Args{Action: "scheduled"},
		SpecKind: schedule.Cron, TZ: "UTC", Overlap: schedule.Skip, RunOnStart: true}
	const day = 24 * time.Hour
	switch {
	case every == 7*day:
		def.Spec = "0 0 * * 1"
	case every == day:
		def.Spec = "0 0 * * *"
	case every < day && day%every == 0 && every%time.Hour == 0:
		def.Spec = fmt.Sprintf("0 */%d * * *", every/time.Hour)
	case every < time.Hour && time.Hour%every == 0 && every%time.Minute == 0:
		def.Spec = fmt.Sprintf("*/%d * * * *", every/time.Minute)
	default:
		def.SpecKind, def.Spec = schedule.Interval, every.String()
	}
	return def
}

func (service *Service) RetentionTask() housekeeping.Task {
	directory := service.Directory()
	return housekeeping.Task{Name: "platform.backup_retention", Timeout: time.Minute, Run: func(context.Context) (housekeeping.Result, error) {
		var deleted int
		for kind, keep := range map[backup.Kind]int{backup.KindScheduled: backup.ScheduledRetention, backup.KindPreMigration: backup.PreMigrationRetention} {
			entries, err := backup.List(directory)
			if err != nil {
				return housekeeping.Result{}, err
			}
			before := len(entries)
			if err := backup.Prune(directory, kind, keep); err != nil {
				return housekeeping.Result{}, err
			}
			after, err := backup.List(directory)
			if err != nil {
				return housekeeping.Result{}, err
			}
			deleted += before - len(after)
		}
		return housekeeping.Result{Deleted: deleted}, nil
	}}
}
