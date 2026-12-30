package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/riverqueue/river/rivertype"

	"context"
	"strconv"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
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

// R8 supplies queue dispatch and any kind-specific fallback.
func (app *App) failDownload(ctx context.Context, tx *store.Tx, row *ent.Download, client downloads.FailureClient, reason string, options policy.ActionParams) error {
	return downloads.FailDownload(ctx, tx, row, client, reason, options, app.enqueueSeed, app.requestTargetRedownloads)
}

// requestTargetRedownloads upserts a redownload-lane SearchIntent per
// target that is not imported or not wanted (DLD-089 step 4), subject to the
// per-(item, slot) recurrence guard (DLD-093).
func (app *App) requestTargetRedownloads(ctx context.Context, tx *store.Tx, id string, now time.Time) error {
	targets, err := downloads.Targets(ctx, tx, id)
	if err != nil {
		return err
	}
	queued := false
	for _, target := range targets {
		if target.Outcome == downloadtarget.OutcomeImported || target.Outcome == downloadtarget.OutcomeNotWanted {
			continue
		}
		recent, err := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGT(now.Add(-downloads.RedownloadWindow)),
			download.HasTargetsWith(downloadtarget.ItemIDEQ(target.ItemID), downloadtarget.SlotDefinitionIDEQ(target.SlotDefinitionID))).Count(ctx)
		if err != nil {
			return err
		}
		if recent >= downloads.RedownloadLimit {
			if err := tx.Publish(ctx, "activity", "search.intent_dropped", map[string]any{"type": "search.intent_dropped", "reason": "recurrence",
				"itemId": strconv.FormatInt(target.ItemID, 10), "slot": target.SlotDefinitionID}); err != nil {
				return err
			}
			continue
		}
		ok, err := managed.EnqueueSearchIntent(ctx, tx, managed.SearchIntentInput{ItemID: target.ItemID, Slot: target.SlotDefinitionID,
			Lane: searchintent.LaneRedownload, Reason: "redownload"})
		if err != nil {
			return err
		}
		queued = queued || ok
	}
	if queued {
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, managed.SearchQueueDispatchArgs{}, nil)
	}
	return err
}

// runningPolicyClocks lists a download's running clocks with the threshold
// that would fire, for the queue API (DLD-061).
// tvPolicyFailed runs the failure handler when a policy failed a TV
// download; other TV failures keep their existing handling.
func (work attempt) tvPolicyFailed(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	options, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, row.ID, row.Detail)
	if err != nil || !fromPolicy {
		return err
	}
	subject := downloads.NZBFastPolicySubject("tv")
	if work.job.Args.TorrentTarget != "" {
		subject = downloads.PolicySubject{Caps: dlclient.Caps{Protocol: dlclient.Torrent}, ClientID: downloads.PolicyClientTorrent, MediaKind: "tv"}
	}
	return work.policyFailed(ctx, tx, row, subject, row.Detail, options)
}

// R7b supplies import reason classification through this typed callback.
func (work attempt) downloadPolicy() *downloads.PolicyAttempt {
	var row *rivertype.JobRow
	var requester string
	if work.job != nil {
		row, requester = work.job.JobRow, work.job.Args.Requester
	}
	return downloads.NewPolicyAttempt(work.app.store, work.app.downloadWorkers(), &work.app.clientSnapshots,
		work.fence, row, requester, observationDelay, work.app.clock, work.app.downloadNetwork, func(ctx context.Context, catalog *ent.Client) (func(string) string, error) {
			reasons, err := loadImportReasonPolicy(ctx, catalog)
			if err != nil {
				return nil, err
			}
			return func(detail string) string { return importReasonClass(reasons, detail) }, nil
		})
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

// importReasonClass stays with the import reason callback until R7b.
func importReasonClass(reasons importpipeline.Policy, detail string) string {
	return string(reasons.DetailClass(detail))
}
