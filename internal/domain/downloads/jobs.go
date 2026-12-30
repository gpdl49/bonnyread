package downloads

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type HoldResolver interface {
	ResolveDownloadHolds(context.Context, *store.Tx, string) error
}

type Jobs struct {
	orphanQueueMu   sync.Mutex
	orphanQueue     orphanQueueSample
	orphanClients   OrphanClients
	store           *store.Store
	downloadDir     string
	snapshots       *ClientSnapshots
	connection      func(context.Context) (*torrenttransport.Connection, error)
	nzbfastProbe    func() func(context.Context) error
	hasNZBFast      func() bool
	schedules       func() *schedule.Scheduler
	clock           func() time.Time
	holdResolver    HoldResolver
	publishActivity func(context.Context, *store.Tx, string, int64) error
}

func NewJobs(db *store.Store, root string, snapshots *ClientSnapshots, connection func(context.Context) (*torrenttransport.Connection, error),
	nzbfastProbe func() func(context.Context) error, hasNZBFast func() bool, schedules func() *schedule.Scheduler,
	clock func() time.Time, holdResolver HoldResolver,
	publishActivity func(context.Context, *store.Tx, string, int64) error) *Jobs {
	return &Jobs{store: db, downloadDir: root, snapshots: snapshots, connection: connection, nzbfastProbe: nzbfastProbe,
		hasNZBFast: hasNZBFast, schedules: schedules, clock: clock, holdResolver: holdResolver, publishActivity: publishActivity}
}

func (*Jobs) Name() string { return "downloads" }

func (jobs *Jobs) Register(r *registry.Registrar) error {
	poll, orphan := PollKind(), OrphanKind()
	return errors.Join(
		registry.Job(r, &downloadClientPollWorker{jobs: jobs}, registry.JobOptions{Schedule: &poll}),
		registry.Job(r, jobs.ClientActionWorker(), registry.JobOptions{}),
		registry.Job(r, &downloadOrphanWorker{jobs: jobs}, registry.JobOptions{Schedule: &orphan}),
	)
}

func (jobs *Jobs) ClientActionWorker() river.Worker[ClientActionArgs] {
	return &clientActionWorker{jobs: jobs}
}

func PollKind() schedule.Kind {
	return schedule.Kind{Name: ClientPollArgs{}.Kind(), Priority: schedule.PriorityHigh, MinInterval: time.Second}
}

func OrphanKind() schedule.Kind {
	return schedule.Kind{Name: OrphanArgs{}.Kind(), Priority: schedule.PriorityBackground, UniqueOpts: managed.IndexerPendingUnique()}
}

func OrphanSchedule() schedule.Def {
	return schedule.Def{Key: "system:downloads.orphans", Kind: OrphanArgs{}.Kind(),
		SpecKind: schedule.Interval, Spec: downloadOrphanInterval.String(), Overlap: schedule.Skip}
}
