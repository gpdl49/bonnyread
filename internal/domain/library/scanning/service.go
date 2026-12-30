package scanning

import (
	"context"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

type Hooks struct {
	Parser       func() releaseparser.Engine
	MovieCatalog func(context.Context, *ent.RootFolder, *libraryscan.Input) error
	TVCatalog    func(context.Context, *ent.RootFolder, *libraryscan.Input) error
	Subtitles    func() libraryscan.SubtitleObserver

	EvidenceName      func(context.Context, *ent.Client, *ent.RootFolder, *ent.CatalogFile, string) (string, error)
	ProbeFile         func(context.Context, *ent.RootFolder, libraryscan.Entry) (libraryscan.MediaInfo, error)
	FileQuality       func(releaseparser.Engine, rootfolder.MediaKind, string, string, *libraryscan.MediaInfo) string
	FollowSlotPath    func(context.Context, *store.Tx, *identity.AuditSink, *ent.RootFolder, libraryscan.Move) error
	FileDeletedNotice func(context.Context, *store.Tx, *ent.CatalogFile, bool, int64, string) (func() error, error)
	LinkTV            func(context.Context, *store.Tx, string, libraryscan.Link, string) (bool, error)
	LinkMovie         func(context.Context, *store.Tx, string, libraryscan.Link, string) (bool, error)
	PublishTVCoverage func(context.Context, *store.Tx, map[int64]bool) error
	PublishFiles      func(context.Context, *store.Tx, int64) error
	ExtraDeleted      func(context.Context, *store.Tx, *ent.CatalogFileExtra, string) error
}

// Service owns scan reconciliation and the node's optional watcher state.
type Service struct {
	store      *store.Store
	rootLock   sync.Locker
	transact   identity.AuditTransaction
	grace      time.Duration
	hooks      Hooks
	leases     *libraryscan.Leases
	supervisor *libraryscan.Supervisor
	suppressor *libraryscan.Suppressor

	prober       libraryscan.Prober
	importProber libraryscan.Prober

	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func New(db *store.Store, rootLock sync.Locker, transact identity.AuditTransaction, grace time.Duration, hooks Hooks) *Service {
	return &Service{store: db, rootLock: rootLock, transact: transact, grace: grace, hooks: hooks}
}

type WatchOptions struct {
	NodeID                string
	TTL, Follow, Debounce time.Duration
	Prober, ImportProber  libraryscan.Prober
}

// ConfigureWatchers is called at composition time before the service starts.
func (service *Service) ConfigureWatchers(options WatchOptions) {
	nodeID := options.NodeID
	if nodeID == "" {
		nodeID = "local"
	}
	service.suppressor = &libraryscan.Suppressor{}
	service.prober, service.importProber = options.Prober, options.ImportProber
	service.leases = &libraryscan.Leases{
		DB: service.store.State.DB, Node: nodeID, TTL: options.TTL, Pool: libraryscan.LeasePool,
	}
	service.supervisor = &libraryscan.Supervisor{
		Leases: service.leases, Follow: options.Follow, Debounce: options.Debounce, Suppressor: service.suppressor,
		Acquired: service.WatcherAcquired, Schedule: service.WatcherSchedule,
	}
}

func (service *Service) Prober() libraryscan.Prober       { return service.prober }
func (service *Service) ImportProber() libraryscan.Prober { return service.importProber }

// SetProber and SetImportProber let fixtures substitute the probe at setup.
func (service *Service) SetProber(prober libraryscan.Prober)       { service.prober = prober }
func (service *Service) SetImportProber(prober libraryscan.Prober) { service.importProber = prober }

func (service *Service) LeaseHolder(ctx context.Context, key string) (string, bool, error) {
	return service.leases.Holder(ctx, key)
}

func (service *Service) AcquireLease(ctx context.Context, key string) (libraryscan.Lease, bool, error) {
	return service.leases.Acquire(ctx, key)
}

func (service *Service) Suppressed(rootID, rel string) bool {
	return service.suppressor.Suppressed(rootID, rel)
}

func Register(r *registry.Registrar, service func() *Service) error {
	kind := schedule.KindOf(Args{})
	return registry.Job(r, &worker{service: service}, registry.JobOptions{Schedule: &kind})
}

func Schedule() schedule.Def {
	return schedule.Def{Key: "system:library.scan", Kind: (Args{}).Kind(),
		Args:     Args{Mode: ModeSchedule, Trigger: TriggerSchedule},
		SpecKind: schedule.Interval, Spec: ScheduleInterval.String(), Overlap: schedule.Skip}
}
