package profiles

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/bundled"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Service runs the profile database lifecycle on the application store.
type Service struct {
	store        *store.Store
	repo         *pcdstore.Repository
	transact     identity.AuditTransaction
	newCutoff    func(*ent.Client) wanted.CutoffFunc
	loadSnapshot func() (*bundled.Snapshot, bool, error)
	schemaURL    func() string
	extensionURL func() string
	seedDefaults bool
	holds        HoldResolvers
}

// HoldResolvers keep the kind-specific jobs in their R8 application adapters.
type HoldResolvers struct {
	Movie func(context.Context, *store.Tx, *ent.PendingGrabQuery) error
	TV    func(context.Context, *store.Tx, *ent.PendingGrabQuery) error
}

type Sources struct {
	LoadSnapshot func() (*bundled.Snapshot, bool, error)
	SchemaURL    func() string
	ExtensionURL func() string
}

func New(db *store.Store, repo *pcdstore.Repository, transact identity.AuditTransaction,
	newCutoff func(*ent.Client) wanted.CutoffFunc, sources Sources, holds HoldResolvers, seedDefaults bool,
) *Service {
	return &Service{store: db, repo: repo, transact: transact, newCutoff: newCutoff,
		loadSnapshot: sources.LoadSnapshot, schemaURL: sources.SchemaURL, extensionURL: sources.ExtensionURL, seedDefaults: seedDefaults, holds: holds}
}

func (app *Service) SeedDefaultsEnabled() bool { return app.seedDefaults }

func (*Service) Name() string { return "profiles" }

func (app *Service) Register(r *registry.Registrar) error {
	due, defaults := DueKind(), DefaultsKind()
	unscheduled := registry.JobOptions{}
	return errors.Join(
		registry.Job(r, &pcdSyncWorker{app: app}, unscheduled),
		registry.Job(r, &pcdPreviewWorker{app: app}, unscheduled),
		registry.Job(r, &pcdScheduleWorker{app: app}, registry.JobOptions{Schedule: &due}),
		registry.Job(r, &pcdDefaultsWorker{app: app}, registry.JobOptions{Schedule: &defaults}),
		registry.Job(r, &pcdPublishWorker{app: app}, unscheduled),
		registry.Job(r, &pcdExtensionWorker{app: app}, unscheduled),
		registry.Job(r, &holdChangeWorker{app: app}, unscheduled),
	)
}

func DueKind() schedule.Kind {
	return schedule.Kind{Name: ScheduleArgs{}.Kind(), UniqueOpts: SyncUnique()}
}

func DefaultsKind() schedule.Kind {
	return schedule.Kind{Name: DefaultsArgs{}.Kind(), UniqueOpts: SyncUnique()}
}

func DueSchedule() schedule.Def {
	return schedule.Def{Key: "system:pcd.schedule", Kind: ScheduleArgs{}.Kind(),
		SpecKind: schedule.Interval, Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true}
}

func DefaultsSchedule(enabled bool) schedule.Def {
	return schedule.Def{Key: "system:pcd.defaults", Kind: DefaultsArgs{}.Kind(),
		SpecKind: schedule.Interval, Spec: (24 * time.Hour).String(), Overlap: schedule.Skip, RunOnStart: true, Disabled: !enabled}
}

func (app *Service) RegisterGarbageCollection(register housekeeping.RegisterTask) error {
	return register("profiles.pcd_objects", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		result, err := app.repo.CollectPcdGarbage(ctx)
		return housekeeping.Result{Deleted: result.TreeFiles + result.Blobs}, err
	})
}
