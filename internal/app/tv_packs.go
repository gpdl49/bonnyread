package app

import (
	"errors"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

// R8d composes the shared runtime and ports for the TV pack module.
func (app *App) tvPacks() *tv.Packs {
	return app.tvSearch().Packs(tv.PackRuntime{
		NodeID: app.nodeID, DownloadDir: app.downloadDir, StateDir: app.stateDir, UsenetTarget: app.nzbfastTarget,
		Roots: &app.rootMu, RootWait: rootSlotWait, Files: app.files, Downloader: app.downloader, Parser: app.releaseParser,
	}, tv.PackPorts{
		Clock: app.clock, DownloadSpace: app.downloadSpace, FetchIndexerPayload: app.managed.FetchIndexerPayload,
		IndexerProblem: httpapi.ManagedProblem,
		ValidationRefused: func(err error) bool {
			var refusal *httpapi.Problem
			return errors.As(tvProblem(err), &refusal) && refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError
		},
		CaptureUsenetTarget: app.captureNZBFastTarget, RecordBlockedSubmission: recordBlockedSubmission,
		UsenetOutage: app.usenetOutage, RememberUsenetOutage: rememberUsenetOutage, FailDownload: app.downloadFailures().FailDownload,
		PlanFailedUsenetCleanup: app.planFailedUsenetCleanup, PlanImportedUsenetCleanup: app.planImportedUsenetCleanup,
		AvailableBytes: availableDirectoryBytes, SuppressWatch: app.SuppressWatch, EnqueueMetadata: app.enqueueMetadata,
	})
}
