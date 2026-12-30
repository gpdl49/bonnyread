package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"

	"context"
	"strconv"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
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
	return work.app.failDownload(ctx, tx, row, failureClient{
		torrent: subject.Caps.Protocol == dlclient.Torrent, blackhole: subject.Blackhole,
		torrentTarget: work.job.Args.TorrentTarget,
	}, reason, options)
}

// failureClient says which client holds a failed Download.
type failureClient struct {
	torrent, blackhole bool
	// torrentTarget fills in a torrent row that does not record its client.
	torrentTarget string
}

// failDownload applies the DLD-089 options to a Download that the caller has
// moved to failed, in the same transaction: the blocklist entry, the torrent
// client disposition and the redownload. NZBFast removal is planned by
// planFailedUsenetCleanup (DLD-104).
func (app *App) failDownload(ctx context.Context, tx *store.Tx, row *ent.Download, client failureClient, reason string, options policy.ActionParams) error {
	now := time.Now().UTC()
	if options.Blocklist {
		protocol := blocklist.ProtocolUsenet
		if client.torrent {
			protocol = blocklist.ProtocolTorrent
		}
		if err := downloads.BlocklistRelease(ctx, tx, row, reason, protocol, downloads.KnownPublic(row.Private), now); err != nil {
			return err
		}
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetFailedAt(now)
	seed := false
	if client.torrent && row.ClientID != "" && !client.blackhole {
		// The torrent stays with the seeding manager, which applies any
		// removal (DLD-058, DLD-089 step 3).
		update.SetRetention(download.RetentionSeeding)
		if removal := downloads.RemovalFor(options.ClientDisposition); removal != nil {
			update.SetRemoval(*removal).SetRetentionDetail(retentionFailureRemoval)
		} else {
			update.SetRetentionDetail(retentionKeptFailure)
		}
		if row.TorrentTarget == "" && client.torrentTarget != "" {
			update.SetTorrentTarget(client.torrentTarget)
		}
		seed = true
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if seed {
		if err := app.enqueueSeed(ctx, tx, updated, 0); err != nil {
			return err
		}
	}
	if options.Search {
		return app.requestTargetRedownloads(ctx, tx, row.ID, now)
	}
	return nil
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
		recent, err := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGT(now.Add(-redownloadWindow)),
			download.HasTargetsWith(downloadtarget.ItemIDEQ(target.ItemID), downloadtarget.SlotDefinitionIDEQ(target.SlotDefinitionID))).Count(ctx)
		if err != nil {
			return err
		}
		if recent >= redownloadLimit {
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
	return downloads.NewPolicyAttempt(work.app.store, work.app.downloadWorkers(), &work.app.clientSnapshots,
		work.fence, work.job.JobRow, work.job.Args.Requester, observationDelay, work.app.clock, work.app.downloadNetwork, func(ctx context.Context, catalog *ent.Client) (func(string) string, error) {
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
