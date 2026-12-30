package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d composes the shared download, staging and import ports for movie work.
// Bind attempt methods to the already claimed job and root state.
func (app *App) movieAttempt(work workflow.Attempt) *movie.DownloadAttempt {
	routing := work.ClientRouting(app.store, app.nzbfastTarget, recordBlockedSubmission)
	return app.movieSearch().DownloadAttempt(work, &app.rootMu, movie.DownloadRuntime{
		BlackholeOwner: app.blackholeOwner, ClientSnapshots: &app.clientSnapshots, StateDir: app.stateDir, Files: app.files, Downloader: app.downloader, DownloadDir: app.downloadDir, UsenetTarget: app.nzbfastTarget,
	}, movie.DownloadPorts{
		PublishDownload: publishDownloadRow,
		StagingSubject:  stagingSubject,
		TorrentClient:   app.torrentClient,
		TorrentContentAfterMetadata: func(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter, mediaKind string, match *dlclient.Observation) (string, error) {
			return app.downloadPolicy(work).TorrentContentAfterMetadata(ctx, row, adapter, mediaKind, match)
		},
		DownloadNetwork:  app.downloadNetwork,
		DownloadDegraded: app.downloadDegraded,
		Staged:           app.staged,
		InspectStaged:    app.inspectStaged,
		VerifyPack:       tv.PackEvidence{},
		SuppressWatch:    app.SuppressWatch,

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
		BlocklistNativeFailure: downloads.BlocklistNativeFailure,
		RedownloadTargets:      app.downloadFailures().RedownloadTargets,
		PlanFailedCleanup:      app.planFailedUsenetCleanup,
		PlanImportedCleanup:    app.planImportedUsenetCleanup,
		CheckSample:            app.checkSample,
		Clock:                  app.clock,

		AvailableBytes: availableDirectoryBytes,

		StartSeeding: func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return workflow.StartSeeding(ctx, tx, row, func() string { return work.Job.Args.TorrentTarget }, app.enqueueSeed)
		},
	})
}
