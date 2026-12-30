package tv

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type PackFiles interface {
	DownloadDir(storage, category, marker string) (string, error)
	Inspect(context.Context, string) (placement.Fingerprint, error)
	WalkDownload(string, fs.WalkDirFunc) error
	OpenPackLibrary(string, uuid.UUID) (*os.Root, error)
	PreparePack(context.Context, *os.Root, uuid.UUID, placement.Effect) (*placement.PreparedPack, error)
}

type PackRuntime struct {
	NodeID, DownloadDir, StateDir, UsenetTarget string
	Roots                                       *libraryroots.State
	RootWait                                    time.Duration
	Files                                       PackFiles
	Downloader                                  UsenetObserver
	Parser                                      releaseparser.Engine
}

type PackPorts struct {
	Clock                     func() time.Time
	DownloadSpace             func(context.Context) evaluate.Space
	FetchIndexerPayload       func(context.Context, *ent.Indexer, string, bool) ([]byte, error)
	IndexerProblem            func(error) error
	ValidationRefused         func(error) bool
	CaptureUsenetTarget       func(context.Context, *store.Tx, *ent.Download) error
	RecordBlockedSubmission   func(context.Context, *store.Tx, *ent.Download) error
	UsenetOutage              func(context.Context, *ent.Download, string) health.NetworkStatus
	RememberUsenetOutage      func(context.Context, *store.Tx, *ent.Download, health.NetworkStatus) error
	FailDownload              func(context.Context, *store.Tx, *ent.Download, downloads.FailureClient, string, policy.ActionParams) error
	PlanFailedUsenetCleanup   func(context.Context, *store.Tx, string, string) error
	PlanImportedUsenetCleanup func(context.Context, *store.Tx, string) error
	AvailableBytes            func(*os.Root) (*int64, error)
	SuppressWatch             func(string, string)
	EnqueueMetadata           func(context.Context, *store.Tx, string, int64, string, string, string) error
}

type Packs struct {
	store   *store.Store
	search  *Search
	runtime PackRuntime
	ports   PackPorts
}

func (s *Search) Packs(runtime PackRuntime, ports PackPorts) *Packs {
	return &Packs{store: s.db, search: s, runtime: runtime, ports: ports}
}

// holdPackTitle takes the title key of a TV pack import's series or snoozes
// the job.
func (s *Packs) holdPackTitle(ctx context.Context, job *rivertype.JobRow, titleSlotID int64) (*jobkey.Ring, context.Context, error) {
	slot, err := s.store.Catalog.TitleSlot.Get(ctx, titleSlotID)
	if err != nil {
		return nil, ctx, err
	}
	return workflow.HoldKey(ctx, s.store, s.runtime.NodeID, job, jobkey.Title(slot.TitleID), libraryroots.KeyBusySnooze)
}

type Module struct {
	db    *store.Store
	packs func() *Packs
}

func NewModule(db *store.Store, packs func() *Packs) *Module {
	return &Module{db: db, packs: packs}
}

func (*Module) Name() string { return "tv" }

func (m *Module) Register(r *registry.Registrar) error {
	return errors.Join(
		RegisterImportRecovery(r, m.db),
		registry.Job(r, NewPackWorker(m.packs), registry.JobOptions{}),
		registry.Job(r, NewPackImportWorker(m.packs), registry.JobOptions{
			Timeout: func([]byte) time.Duration { return workflow.TVFileTimeout },
		}),
	)
}

func NewPackWorker(packs func() *Packs) *PackWorker {
	return &PackWorker{service: packs}
}

func NewPackImportWorker(packs func() *Packs) *PackImportWorker {
	return &PackImportWorker{service: packs}
}

func (s *Packs) ValidateSubmission(ctx context.Context, tx *store.Tx, row *ent.Download, source *ent.Indexer) error {
	return packAttempt{app: s}.validate(ctx, tx, row, source)
}

func (s *Packs) ImportAttempt(job *river.Job[PackImportArgs], fence store.Fence, version int64) PackImportAttempt {
	return PackImportAttempt{app: s, Job: job, Fence: fence, Version: version}
}
