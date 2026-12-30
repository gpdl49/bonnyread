package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	importing "github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/riverqueue/river/rivertype"

	"context"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// policyFailed is the DLD-089 failure handler for a policy fail of a TV
// download, or of a movie Usenet download. It runs in the transaction that
// moved the Download to failed. Movie torrents use torrentFailed.
func (app *App) policyFailed(work workflow.Attempt, ctx context.Context, tx *store.Tx, row *ent.Download, subject downloads.PolicySubject, reason string, options policy.ActionParams) error {
	// Automatic grabs search again if the policy asks for it.
	options.Search = options.Search && work.Job.Args.Requester == ""
	return app.failDownload(ctx, tx, row, downloads.FailureClient{
		Torrent: subject.Caps.Protocol == dlclient.Torrent, Blackhole: subject.Blackhole,
		TorrentTarget: work.Job.Args.TorrentTarget,
	}, reason, options)
}

// R8d composes queue dispatch and the shared failure operation.
func (app *App) failDownload(ctx context.Context, tx *store.Tx, row *ent.Download, client downloads.FailureClient, reason string, options policy.ActionParams) error {
	return downloads.FailDownload(ctx, tx, row, client, reason, options, app.enqueueSeed, app.requestTargetRedownloads)
}

// R8d composes the shared redownload operation.
func (app *App) requestTargetRedownloads(ctx context.Context, tx *store.Tx, id string, now time.Time) error {
	return downloads.RequestTargetRedownloads(ctx, app.store, tx, id, now)
}

// runningPolicyClocks lists a download's running clocks with the threshold
// that would fire, for the queue API (DLD-061).
// The importing service supplies reason classification through a typed callback.
func (app *App) downloadPolicy(work workflow.Attempt) *downloads.PolicyAttempt {
	var row *rivertype.JobRow
	var requester string
	if work.Job != nil {
		row, requester = work.Job.JobRow, work.Job.Args.Requester
	}
	return downloads.NewPolicyAttempt(app.store, app.downloadWorkers(), &app.clientSnapshots,
		work.Fence, row, requester, observationDelay, app.clock, app.downloadNetwork, importing.ReasonClassifier)
}

func checkDownloadContent(app *App, work workflow.Attempt, ctx context.Context, row *ent.Download, mediaKind string, files []dlclient.File, caps dlclient.Caps) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	return app.downloadPolicy(work).ContentCheck(ctx, row, mediaKind, files, caps)
}
