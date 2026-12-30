package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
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
func (work attempt) policyFailed(ctx context.Context, tx *store.Tx, row *ent.Download, subject downloads.PolicySubject, reason string, options policy.ActionParams) error {
	// Automatic grabs search again if the policy asks for it.
	options.Search = options.Search && work.job.Args.Requester == ""
	return work.app.failDownload(ctx, tx, row, downloads.FailureClient{
		Torrent: subject.Caps.Protocol == dlclient.Torrent, Blackhole: subject.Blackhole,
		TorrentTarget: work.job.Args.TorrentTarget,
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
func (work attempt) downloadPolicy() *downloads.PolicyAttempt {
	var row *rivertype.JobRow
	var requester string
	if work.job != nil {
		row, requester = work.job.JobRow, work.job.Args.Requester
	}
	return downloads.NewPolicyAttempt(work.app.store, work.app.downloadWorkers(), &work.app.clientSnapshots,
		work.fence, row, requester, observationDelay, work.app.clock, work.app.downloadNetwork, importing.ReasonClassifier)
}

func (work attempt) applyDownloadPolicy(ctx context.Context, row *ent.Download, subject downloads.PolicySubject, obs *dlclient.Observation) (*ent.Download, *downloads.PolicyFailure, error) {
	return work.downloadPolicy().Apply(ctx, row, subject, obs)
}

func (work attempt) contentCheck(ctx context.Context, row *ent.Download, mediaKind string, files []dlclient.File, caps dlclient.Caps) (string, error) {
	if len(files) == 0 {
		return "", nil
	}
	return work.downloadPolicy().ContentCheck(ctx, row, mediaKind, files, caps)
}

func (work attempt) torrentContentAfterMetadata(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter, mediaKind string, match *dlclient.Observation) (string, error) {
	return work.downloadPolicy().TorrentContentAfterMetadata(ctx, row, adapter, mediaKind, match)
}
