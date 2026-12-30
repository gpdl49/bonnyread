package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"os"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d composes the shared download services around the TV attempt.
func (app *App) tvAttempt(work workflow.Attempt) *tv.DownloadAttempt {
	routing := work.ClientRouting(app.store, app.nzbfastTarget, recordBlockedSubmission)
	return app.tvSearch().DownloadAttempt(work, &app.rootMu, tv.DownloadRuntime{
		Files: app.files, Downloader: app.downloader, ClientSnapshots: &app.clientSnapshots,
		DownloadDir: app.downloadDir, StateDir: app.stateDir, UsenetTarget: app.nzbfastTarget,
	}, tv.DownloadPorts{
		PublishDownload:   publishDownloadRow,
		StagingSubject:    stagingSubject,
		WriteFileMetadata: app.writeFileMetadata,
		DownloadNetwork:   app.downloadNetwork,
		TorrentClient:     app.torrentClient,
		TorrentContentAfterMetadata: func(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter, mediaKind string, match *dlclient.Observation) (string, error) {
			return app.downloadPolicy(work).TorrentContentAfterMetadata(ctx, row, adapter, mediaKind, match)
		},
		RestoreTorrentTarget:  routing.RestoreTorrentTarget,
		BlockClientSubmission: routing.BlockSubmission,
		DeferClientSubmission: routing.DeferSubmission,
		ContentCheck: func(ctx context.Context, row *ent.Download, mediaKind string, files []dlclient.File, caps dlclient.Caps) (string, error) {
			return checkDownloadContent(app, work, ctx, row, mediaKind, files, caps)
		},
		RememberObservedUsenetTarget: routing.RememberObservedUsenetTarget,
		ApplyDownloadPolicy: func(ctx context.Context, row *ent.Download, subject downloads.PolicySubject, obs *dlclient.Observation) (*ent.Download, *downloads.PolicyFailure, error) {
			return app.downloadPolicy(work).Apply(ctx, row, subject, obs)
		},
		SettleCompletion: func(ctx context.Context, row *ent.Download, storage string) (bool, error) {
			return app.settleCompletion(work, ctx, row, storage)
		},
		UsenetOutage:         app.usenetOutage,
		RememberUsenetOutage: rememberUsenetOutage,
		PolicyFailed: func(ctx context.Context, tx *store.Tx, row *ent.Download, subject downloads.PolicySubject, reason string, options policy.ActionParams) error {
			return app.policyFailed(work, ctx, tx, row, subject, reason, options)
		},
		PlanFailedUsenetCleanup:   app.planFailedUsenetCleanup,
		PlanImportedUsenetCleanup: app.planImportedUsenetCleanup,
		CheckSample:               app.checkSample,
		AvailableBytes:            availableDirectoryBytes,
		ObserveImportedSubtitles: func(ctx context.Context, root *ent.RootFolder, dir *os.Root, path string, size int64) libraryscan.SubtitleObservation {
			return app.subtitleObserver().ObserveImportedSubtitles(ctx, root, dir, path, size)
		},
		SuppressWatch: app.SuppressWatch,
		HoldRoot: func(ctx context.Context, rootID string) (func(), error) {
			return work.HoldRoot(ctx, rootID, rootSlotWait)
		},
		FileDeletedNotice: func(ctx context.Context, tx *store.Tx, file *ent.CatalogFile) (func() error, error) {
			return tv.FileDeletedNotice(ctx, tx, file, contract.FileDeletedUpgrade)
		},
		EnqueueMetadata: app.enqueueMetadata,
	})
}
