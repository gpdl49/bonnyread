package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
)

// R8d composes the shared download, staging and import ports for movie work.
// Bind attempt methods to the already claimed job and root state.
func (work attempt) movieAttempt() *movie.DownloadAttempt {
	app := work.app
	return app.movieSearch().DownloadAttempt(work.shared(), &app.rootMu, movie.DownloadRuntime{
		BlackholeOwner: app.blackholeOwner, ClientSnapshots: &app.clientSnapshots, StateDir: app.stateDir, Files: app.files, Downloader: app.downloader, DownloadDir: app.downloadDir, UsenetTarget: app.nzbfastTarget,
	}, movie.DownloadPorts{
		PublishDownload:             publishDownloadRow,
		StagingSubject:              stagingSubject,
		TorrentClient:               app.torrentClient,
		TorrentContentAfterMetadata: work.torrentContentAfterMetadata,
		DownloadNetwork:             app.downloadNetwork,
		DownloadDegraded:            app.downloadDegraded,
		Staged:                      app.staged,
		InspectStaged:               app.inspectStaged,
		VerifyPack:                  work.verifyImportedPack,
		SuppressWatch:               app.SuppressWatch,

		RestoreTorrentTarget:  work.restoreTorrentTarget,
		BlockClientSubmission: work.blockClientSubmission,
		DeferClientSubmission: work.deferClientSubmission,

		ContentCheck:                 work.contentCheck,
		RememberObservedUsenetTarget: work.rememberObservedUsenetTarget,
		ApplyDownloadPolicy:          work.applyDownloadPolicy,
		SettleCompletion:             work.settleCompletion,

		UsenetOutage:         app.usenetOutage,
		RememberUsenetOutage: rememberUsenetOutage,

		PolicyFailed:           work.policyFailed,
		BlocklistNativeFailure: downloads.BlocklistNativeFailure,
		RedownloadTargets:      app.requestTargetRedownloads,
		PlanFailedCleanup:      app.planFailedUsenetCleanup,
		PlanImportedCleanup:    app.planImportedUsenetCleanup,
		CheckSample:            app.checkSample,
		Clock:                  app.clock,

		AvailableBytes: availableDirectoryBytes,

		StartSeeding: work.startSeeding,
	})
}
