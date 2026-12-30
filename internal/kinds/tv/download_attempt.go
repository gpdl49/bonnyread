package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	"context"
	"os"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/library/roots"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type ImportFiles interface {
	importing.PayloadFiles
	importing.SourceReleaser
	Commit(context.Context, placement.Effect) (placement.Transfer, error)
}

type DownloadRuntime struct {
	KeepCompleted                       bool
	ClientSnapshots                     *downloads.ClientSnapshots
	Files                               ImportFiles
	Downloader                          UsenetObserver
	DownloadDir, StateDir, UsenetTarget string
}

type DownloadPorts struct {
	PublishDownload              func(context.Context, *store.Tx, *ent.Download, int64) error
	StagingSubject               func(context.Context, *store.Tx, *ent.Download) (contract.Subject, error)
	WriteFileMetadata            func(context.Context, int64, []metadatawriter.MetadataWriter) error
	DownloadNetwork              downloads.NetworkHealth
	TorrentClient                func(context.Context) (*torrenttransport.Connection, error)
	TorrentContentAfterMetadata  func(context.Context, *ent.Download, dlclient.TorrentAdapter, string, *dlclient.Observation) (string, error)
	RestoreTorrentTarget         func(context.Context, *ent.Download) (*ent.Download, error)
	BlockClientSubmission        func(context.Context, *ent.Download) error
	DeferClientSubmission        func(context.Context, *ent.Download, bool) error
	ContentCheck                 func(context.Context, *ent.Download, string, []dlclient.File, dlclient.Caps) (string, error)
	RememberObservedUsenetTarget func(context.Context, *ent.Download, nzbfast.Observation) (*ent.Download, error)
	ApplyDownloadPolicy          func(context.Context, *ent.Download, downloads.PolicySubject, *dlclient.Observation) (*ent.Download, *downloads.PolicyFailure, error)
	SettleCompletion             func(context.Context, *ent.Download, string) (bool, error)
	UsenetOutage                 func(context.Context, *ent.Download, string) health.NetworkStatus
	RememberUsenetOutage         func(context.Context, *store.Tx, *ent.Download, health.NetworkStatus) error
	PolicyFailed                 func(context.Context, *store.Tx, *ent.Download, downloads.PolicySubject, string, policy.ActionParams) error
	PlanFailedUsenetCleanup      func(context.Context, *store.Tx, string, string) error
	PlanImportedUsenetCleanup    func(context.Context, *store.Tx, string) error
	CheckSample                  func(context.Context, *ent.Download, string, bool, int) (importing.SampleVerdict, error)
	AvailableBytes               func(*os.Root) (*int64, error)
	ObserveImportedSubtitles     func(context.Context, *ent.RootFolder, *os.Root, string, int64) libraryscan.SubtitleObservation
	SuppressWatch                func(string, string)
	HoldRoot                     func(context.Context, string) (func(), error)
	FileDeletedNotice            func(context.Context, *store.Tx, *ent.CatalogFile) (func() error, error)
	EnqueueMetadata              func(context.Context, *store.Tx, string, int64, string, string, string) error
}

type DownloadAttempt struct {
	clientSnapshots *downloads.ClientSnapshots
	workflow.Attempt
	search                              *Search
	roots                               *roots.State
	files                               ImportFiles
	downloader                          UsenetObserver
	downloadDir, stateDir, usenetTarget string
	keepCompleted                       bool
	ports                               DownloadPorts
}

func (s *Search) DownloadAttempt(attempt workflow.Attempt, roots *roots.State, runtime DownloadRuntime, ports DownloadPorts) *DownloadAttempt {
	return &DownloadAttempt{Attempt: attempt, clientSnapshots: runtime.ClientSnapshots, search: s, roots: roots, files: runtime.Files, downloader: runtime.Downloader,
		downloadDir: runtime.DownloadDir, stateDir: runtime.StateDir, keepCompleted: runtime.KeepCompleted, usenetTarget: runtime.UsenetTarget, ports: ports}
}

func (work *DownloadAttempt) complete(ctx context.Context, apply func(*store.Tx) error) error {
	return work.Attempt.Complete(ctx, work.search.db, apply)
}

func (work *DownloadAttempt) holdRoot(ctx context.Context, rootID string) (func(), error) {
	return work.ports.HoldRoot(ctx, rootID)
}

func (work *DownloadAttempt) inspectPayload(ctx context.Context, category, id, storage string) (placement.Effect, error) {
	return importing.InspectPayload(ctx, work.files, category, id, storage)
}

func (work *DownloadAttempt) inspectStaged(ctx context.Context, id, storage string) (placement.Effect, error) {
	dir := downloads.NewStaging(work.search.db, work.downloadDir).Layout().Dir(id)
	return importing.InspectStaged(ctx, work.files, dir, work.downloadDir, id, storage)
}

func (work *DownloadAttempt) staged(path string) bool {
	return downloads.NewStaging(work.search.db, work.downloadDir).Contains(path)
}
