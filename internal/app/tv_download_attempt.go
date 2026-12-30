package app

import (
	"context"
	"os"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d composes the shared download services around the TV attempt.
func (work attempt) tvAttempt() *tv.DownloadAttempt {
	app := work.app
	return app.tvSearch().DownloadAttempt(work.shared(), &app.rootMu, tv.DownloadRuntime{
		Files: app.files, Downloader: app.downloader, ClientSnapshots: &app.clientSnapshots,
		DownloadDir: app.downloadDir, StateDir: app.stateDir, UsenetTarget: app.nzbfastTarget,
	}, tv.DownloadPorts{
		PublishDownload:              publishDownloadRow,
		StagingSubject:               stagingSubject,
		VerifyPack:                   work.verifyImportedPack,
		WriteFileMetadata:            app.writeFileMetadata,
		DownloadNetwork:              app.downloadNetwork,
		TorrentClient:                app.torrentClient,
		TorrentContentAfterMetadata:  work.torrentContentAfterMetadata,
		RestoreTorrentTarget:         work.restoreTorrentTarget,
		BlockClientSubmission:        work.blockClientSubmission,
		DeferClientSubmission:        work.deferClientSubmission,
		ContentCheck:                 work.contentCheck,
		RememberObservedUsenetTarget: work.rememberObservedUsenetTarget,
		ApplyDownloadPolicy:          work.applyDownloadPolicy,
		SettleCompletion:             work.settleCompletion,
		UsenetOutage:                 app.usenetOutage,
		RememberUsenetOutage:         rememberUsenetOutage,
		PolicyFailed:                 work.policyFailed,
		PlanFailedUsenetCleanup:      app.planFailedUsenetCleanup,
		PlanImportedUsenetCleanup:    app.planImportedUsenetCleanup,
		CheckSample:                  app.checkSample,
		AvailableBytes:               availableDirectoryBytes,
		ObserveImportedSubtitles: func(ctx context.Context, root *ent.RootFolder, dir *os.Root, path string, size int64) libraryscan.SubtitleObservation {
			return app.subtitleObserver().ObserveImportedSubtitles(ctx, root, dir, path, size)
		},
		SuppressWatch: app.SuppressWatch,
		HoldRoot:      work.holdRoot,
		FileDeletedNotice: func(ctx context.Context, tx *store.Tx, file *ent.CatalogFile) (func() error, error) {
			return tv.FileDeletedNotice(ctx, tx, file, contract.FileDeletedUpgrade)
		},
		EnqueueMetadata: app.enqueueMetadata,
	})
}
