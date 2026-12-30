package movie

import (
	"context"
	"os"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/riverqueue/river/rivertype"
)

type UsenetClient interface {
	Verify(context.Context, string) error
	Add(context.Context, string, []byte) (nzbfast.AddReceipt, error)
	Observe(context.Context, string, string) (nzbfast.Observation, error)
}

type ImportFiles interface {
	importing.PayloadFiles
	importing.SourceReleaser
	Commit(context.Context, placement.Effect) (placement.Transfer, error)
}

type DownloadPorts struct {
	PublishDownload func(context.Context, *store.Tx, *ent.Download, int64) error
	StagingSubject  func(context.Context, *store.Tx, *ent.Download) (contract.Subject, error)

	TorrentClient               func(context.Context) (*torrenttransport.Connection, error)
	TorrentContentAfterMetadata func(context.Context, *ent.Download, dlclient.TorrentAdapter, string, *dlclient.Observation) (string, error)
	DownloadNetwork             downloads.NetworkHealth
	DownloadDegraded            func(context.Context, *ent.Download) bool
	Staged                      func(string) bool
	InspectStaged               func(context.Context, string, string) (placement.Effect, error)
	VerifyPack                  importing.PackEvidence
	SuppressWatch               func(string, string)

	RestoreTorrentTarget  func(context.Context, *ent.Download) (*ent.Download, error)
	BlockClientSubmission func(context.Context, *ent.Download) error
	DeferClientSubmission func(context.Context, *ent.Download, bool) error

	ContentCheck                 func(context.Context, *ent.Download, string, []dlclient.File, dlclient.Caps) (string, error)
	RememberObservedUsenetTarget func(context.Context, *ent.Download, nzbfast.Observation) (*ent.Download, error)
	ApplyDownloadPolicy          func(context.Context, *ent.Download, downloads.PolicySubject, *dlclient.Observation) (*ent.Download, *downloads.PolicyFailure, error)
	SettleCompletion             func(context.Context, *ent.Download, string) (bool, error)

	UsenetOutage         func(context.Context, *ent.Download, string) health.NetworkStatus
	RememberUsenetOutage func(context.Context, *store.Tx, *ent.Download, health.NetworkStatus) error

	PolicyFailed           func(context.Context, *store.Tx, *ent.Download, downloads.PolicySubject, string, policy.ActionParams) error
	BlocklistNativeFailure func(context.Context, *store.Tx, string, string) (bool, error)
	RedownloadTargets      func(context.Context, *store.Tx, string, time.Time) error
	PlanFailedCleanup      func(context.Context, *store.Tx, string, string) error
	PlanImportedCleanup    func(context.Context, *store.Tx, string) error
	CheckSample            func(context.Context, *ent.Download, string, bool, int) (importing.SampleVerdict, error)
	Clock                  func() time.Time

	AvailableBytes func(*os.Root) (*int64, error)

	StartSeeding func(context.Context, *store.Tx, *ent.Download) error
}

// DownloadAttempt runs a movie action with the dispatcher's job, fence and
// key ring and the library's shared root state.
type DownloadAttempt struct {
	workflow.Attempt
	db              *store.Store
	roots           *roots.State
	engine          releaseparser.Engine
	indexers        *managed.Service
	search          *Search
	files           ImportFiles
	downloader      UsenetClient
	downloadDir     string
	keepCompleted   bool
	usenetTarget    string
	blackholeOwner  model.BlackholeOwner
	clientSnapshots *downloads.ClientSnapshots
	stateDir        string
	ports           DownloadPorts
}

type DownloadRuntime struct {
	KeepCompleted   bool
	BlackholeOwner  model.BlackholeOwner
	ClientSnapshots *downloads.ClientSnapshots
	StateDir        string

	Files        ImportFiles
	Downloader   UsenetClient
	DownloadDir  string
	UsenetTarget string
}

func (s *Search) DownloadAttempt(attempt workflow.Attempt, roots *roots.State, runtime DownloadRuntime, ports DownloadPorts) *DownloadAttempt {
	return &DownloadAttempt{
		Attempt: attempt, db: s.store, roots: roots, engine: s.engine, indexers: s.managed,
		search: s, files: runtime.Files, downloader: runtime.Downloader, downloadDir: runtime.DownloadDir, keepCompleted: runtime.KeepCompleted,
		usenetTarget: runtime.UsenetTarget, blackholeOwner: runtime.BlackholeOwner, clientSnapshots: runtime.ClientSnapshots, stateDir: runtime.StateDir, ports: ports,
	}
}

func (work *DownloadAttempt) complete(ctx context.Context, apply func(*store.Tx) error) error {
	return work.Attempt.Complete(ctx, work.db, apply)
}

func (work *DownloadAttempt) enqueue(ctx context.Context, tx *store.Tx, args workflow.Args, delay time.Duration) (*rivertype.JobRow, error) {
	return work.search.enqueue(ctx, tx, args, delay)
}
