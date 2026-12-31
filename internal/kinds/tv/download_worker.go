package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// FetchTimeout keeps the NZB fetch at the default job timeout. The indexer
// limiter reschedules a request whose slot is past the deadline and otherwise
// waits for it, which would hold the TV queue for up to tvFileTimeout.
const FetchTimeout = 30 * time.Second

// PlanRetryDelay spaces attempts to plan a finished payload that the catalog
// or root refused. Each attempt hashes the whole file.
const PlanRetryDelay = 5 * time.Minute

// UsenetClient is the part of the NZBFast client that names a category.
// Observe finds the marker in every category.
type UsenetClient interface {
	VerifyForCategory(ctx context.Context, category, downloadRoot string) error
	AddForCategory(ctx context.Context, category, marker string, nzb []byte) (nzbfast.AddReceipt, error)
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
}

var _ UsenetClient = (*nzbfast.Client)(nil)

// UsenetObserver observes one TV download in its client.
type UsenetObserver interface {
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
}

// Download advances one TV download. A row whose add intent is committed is
// only ever observed, so a lost response or a retried job cannot add it twice.
func (work *DownloadAttempt) Download(ctx context.Context) error {
	row, err := work.search.db.Catalog.Download.Get(ctx, work.Job.Args.Target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("TV download no longer exists"))
	}
	if err != nil {
		return err
	}
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return river.JobCancel(err)
	}
	// A journaled import belongs to the import worker, whatever the client says.
	if downloadrow.DownloadTerminal(row.Phase) || row.RootFolderID != nil {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if row.TorrentTarget != "" || work.Job.Args.TorrentTarget != "" {
		row, err = work.ports.RestoreTorrentTarget(ctx, row)
		if err != nil {
			return err
		}
		if work.Job.Args.TorrentTarget != "" && work.Job.Args.TorrentTarget != row.TorrentTarget {
			return work.ports.BlockClientSubmission(ctx, row)
		}
		// Jobs without a captured target use the one stored with the grab.
		work.Job.Args.TorrentTarget = row.TorrentTarget
		pack, err := torrentPack(ctx, work.search.db.Catalog, row)
		if err != nil {
			return err
		}
		if pack != nil {
			if row.Phase == download.PhaseImporting {
				return work.complete(ctx, func(*store.Tx) error { return nil })
			}
			row = pack
		}
		return work.downloadTVTorrent(ctx, row)
	}
	if (row.UsenetTarget != "" && row.UsenetTarget != work.usenetTarget) ||
		(work.Job.Args.UsenetTarget != "" && row.UsenetTarget != work.Job.Args.UsenetTarget) {
		return work.ports.BlockClientSubmission(ctx, row)
	}
	client, ok := work.downloader.(UsenetClient)
	if !ok {
		return errors.New("the download client does not support TV")
	}
	if row.AddIntent {
		return work.observeTV(ctx, row, client)
	}
	return work.submitTV(ctx, row, client)
}

func (work *DownloadAttempt) submitTV(ctx context.Context, row *ent.Download, client UsenetClient) error {
	retry := func(detail string, delay time.Duration) error {
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseSubmitting, Detail: detail}, workflow.TVSubmitAction, delay)
	}
	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.downloadDir); err != nil {
		return retry("downloader_settings_unverified", workflow.ObservationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return retry("client_observation_unavailable", workflow.ObservationDelay)
	}
	if found.Phase != string(download.PhaseSubmissionUnknown) || found.Detail != "marker_absent" {
		// The client already has this marker, for example after a database
		// rollback. Spend the intent so that it is never added again.
		if row, err = work.ClaimIntent(ctx, row); err != nil {
			return err
		}
		return work.recordTVClient(ctx, row, found)
	}

	// TV releases are always managed, so the indexer's limits, proxy and
	// health apply. The payload fetch reads only these two fields.
	fetchCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	nzb, err := work.search.managed.FetchManagedPayload(fetchCtx, &ent.Download{ReleaseID: row.ReleaseID, NzbURL: row.NzbURL}, false)
	if err != nil {
		// River retries a fetch that ran out of time, as for other jobs.
		if fetchCtx.Err() != nil {
			return err
		}
		if detail := PermanentFetchFailure(err); detail != "" {
			return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: detail}, "", 0)
		}
		delay := workflow.ObservationDelay
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			delay = max(delay, time.Until(upstream.RetryAt))
		}
		return retry("nzb_fetch_unavailable", delay)
	}
	reason, err := work.ports.ContentCheck(ctx, row, "tv", downloads.NZBFiles(nzb), dlclient.NZBFastAdapter{}.Caps())
	if err != nil {
		return err
	}
	if reason != "" {
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: reason}, "", 0)
	}

	if row, err = work.ClaimIntent(ctx, row); err != nil {
		return err
	}
	receipt, err := client.AddForCategory(ctx, nzbfast.TVCategory, row.ID, nzb)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "add_rejected"}, "", 0)
	case err != nil:
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "add_response_unknown"}, workflow.TVObserveAction, 0)
	case receipt.Held:
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseDuplicateHeld, Detail: "duplicate_acknowledged",
			HeldClientID: receipt.ClientID}, workflow.TVObserveAction, 0)
	default:
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseDownloading, Detail: "add_acknowledged",
			ClientID: receipt.ClientID}, workflow.TVObserveAction, 0)
	}
}

// PermanentFetchFailure returns the failure detail for an error that no
// retry can clear, or "".
func PermanentFetchFailure(err error) string {
	if downloads.ReleaseUnavailable(err) {
		return downloads.DetailReleaseUnavailable
	}
	if errors.Is(err, managed.ErrTorrentClientUnavailable) {
		return "protocol_unsupported"
	}
	var upstream *acquisition.RequestError
	if errors.As(err, &upstream) && (upstream.Class == "auth" || upstream.Class == "definition") {
		return "nzb_fetch_unavailable"
	}
	// The indexer was deleted. Its ID is never reused.
	var mismatch *managed.IndexerPrecondition
	var limited *managed.IndexerTestLimited
	var missing *managed.Error
	if !errors.As(err, &mismatch) && !errors.As(err, &limited) && errors.As(err, &missing) && missing.Status == http.StatusNotFound {
		return "nzb_fetch_unavailable"
	}
	return ""
}

// ClaimIntent commits the download's only add request before the caller
// sends it.
func (work *DownloadAttempt) ClaimIntent(ctx context.Context, row *ent.Download, capture ...func(context.Context, *store.Tx, *ent.Download) error) (*ent.Download, error) {
	var updated *ent.Download
	err := work.search.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.search.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
			return err
		}
		if row.Edges.TvPack != nil {
			source, err := managed.ReadIndexer(ctx, tx.Catalog, valueOf(row.IndexerID))
			if err != nil {
				return err
			}
			if err := work.search.validatePackSubmission(ctx, tx, row, source); err != nil {
				return err
			}
		}
		var err error
		if updated, err = tvcatalog.ClaimTVAddIntent(ctx, tx, row.ID, row.Version); err != nil {
			return err
		}
		for _, apply := range capture {
			if err := apply(ctx, tx, updated); err != nil {
				return err
			}
		}
		if row.TorrentTarget == "" && updated.UsenetTarget == "" {
			if err := work.search.captureNZBFastTarget(ctx, tx, updated); err != nil {
				return err
			}
		}
		return PublishDownload(ctx, tx, updated, "updated")
	})
	return updated, err
}

func (work *DownloadAttempt) observeTV(ctx context.Context, row *ent.Download, client UsenetObserver) error {
	known := row.ClientID
	if known == "" {
		known = row.HeldClientID
	}
	found, err := client.Observe(ctx, row.ID, known)
	if err != nil {
		phase := row.Phase
		if phase == download.PhaseSubmitting {
			phase = download.PhaseSubmissionUnknown
		}
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: phase, Detail: "client_observation_unavailable"}, workflow.TVObserveAction, workflow.ObservationDelay)
	}
	row, err = work.ports.RememberObservedUsenetTarget(ctx, row, found)
	if err != nil {
		return err
	}
	if found.Detail != nzbfast.DetailEncrypted && (row.Phase == download.PhaseDownloading || row.Phase == download.PhaseImportBlocked) {
		updated, failure, err := work.ports.ApplyDownloadPolicy(ctx, row, downloads.NZBFastPolicySubject("tv"), nil)
		if err != nil {
			return err
		}
		row = updated
		if failure != nil && found.Phase == string(row.Phase) {
			found.Phase, found.Detail = string(download.PhaseFailed), failure.Detail()
		}
	}
	return work.recordTVClient(ctx, row, found)
}

// recordTVClient records a complete client observation. The client reports
// "importing" when its payload is finished. That says nothing about the
// library, so it goes through the planner and never becomes imported here.
func (work *DownloadAttempt) recordTVClient(ctx context.Context, row *ent.Download, found nzbfast.Observation) error {
	next := store.TVObservation{Phase: download.Phase(found.Phase), Detail: found.Detail,
		ClientID: found.ClientID, HeldClientID: found.HeldID}
	switch next.Phase {
	case download.PhaseFailed:
		return work.RecordObservation(ctx, row, next, "", 0)
	case download.PhaseImporting:
		if row.Edges.TvPack != nil {
			if _, err := work.torrentPackDirectory(row.ID, found.Storage); err != nil {
				return work.blockPackPayload(ctx, row, next)
			}
			// A direct completion can arrive before the first acknowledged
			// observation. Staging uses the persisted client identity.
			if next.ClientID != "" && (row.ClientID == "" || row.Phase == download.PhaseSubmitting || row.Phase == download.PhaseSubmissionUnknown) {
				next.Phase = download.PhaseDownloading
				return work.RecordObservation(ctx, row, next, workflow.TVObserveAction, 0)
			}
		}
		// Extraction and the processing hold come first (DLD-068, DLD-076).
		if handled, err := work.ports.SettleCompletion(ctx, row, found.Storage); handled {
			return err
		}
		return work.RecordPayload(ctx, row, next, found.Storage)
	default:
		return work.RecordObservation(ctx, row, next, workflow.TVObserveAction, workflow.ObservationDelay)
	}
}

// RecordPayload journals the import of a finished payload and hands it to
// the import worker. A payload that cannot be planned blocks the import.
func (work *DownloadAttempt) RecordPayload(ctx context.Context, row *ent.Download, next store.TVObservation, storage string) error {
	pack, err := torrentPack(ctx, work.search.db.Catalog, row)
	if err != nil {
		return err
	}
	if pack != nil {
		directory, err := work.torrentPackDirectory(row.ID, storage)
		if err != nil {
			return work.blockPackPayload(ctx, row, next)
		}
		return work.complete(ctx, func(tx *store.Tx) error {
			updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseImporting, func(update *ent.DownloadUpdateOne) {
				update.SetDetail(next.Detail).SetClientID(next.ClientID).SetOutputPath(filepath.ToSlash(directory))
			})
			if err != nil {
				return err
			}
			if err := handOffTVPackImport(ctx, tx, work.search.db, pack, updated); err != nil {
				return err
			}
			return PublishDownload(ctx, tx, updated, "updated")
		})
	}
	payload, err := work.InspectImport(ctx, row, storage)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		next.Phase, next.Detail = download.PhaseImportBlocked, "unsafe_or_missing_payload"
		return work.RecordObservation(ctx, row, next, workflow.TVObserveAction, workflow.ObservationDelay)
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		journal, err := work.PlanImport(ctx, tx, payload)
		if err == nil {
			next.Journal = &journal
			return work.applyTV(ctx, tx, row, next, workflow.TVImportAction, 0)
		}
		detail := PlanRefusal(err)
		if detail == "" {
			return err
		}
		next.Phase, next.Detail = download.PhaseImportBlocked, detail
		return work.applyTV(ctx, tx, row, next, workflow.TVObserveAction, PlanRetryDelay)
	})
}

// PlanRefusal returns the workflow detail for a planner decision, or "" for
// any other error.
func PlanRefusal(err error) string {
	switch {
	case errors.Is(err, ErrImportMismatch):
		return "payload_mismatch"
	case errors.Is(err, ErrImportUnavailable):
		return "episode_unavailable"
	case errors.Is(err, ErrImportRoot):
		return "library_root_unavailable"
	case errors.Is(err, ErrImportName):
		return "library_path_unusable"
	default:
		return ""
	}
}

func (work *DownloadAttempt) RecordObservation(ctx context.Context, row *ent.Download, next store.TVObservation, action string, delay time.Duration) error {
	outage := work.ports.UsenetOutage(ctx, row, next.Detail)
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := work.ports.RememberUsenetOutage(ctx, tx, row, outage); err != nil {
			return err
		}
		return work.applyTV(ctx, tx, row, next, action, delay)
	})
}

// applyTV commits the state change, its event and the follow-up job with the
// completion of the current job. A stale row rolls all of them back.
func (work *DownloadAttempt) applyTV(ctx context.Context, tx *store.Tx, row *ent.Download, next store.TVObservation, action string, delay time.Duration) error {
	pack, err := torrentPack(ctx, tx.Catalog, row)
	if err != nil {
		return err
	}
	updated, changed, err := tvcatalog.RecordTVObservation(ctx, tx, row.ID, row.Version, next)
	if err != nil {
		return err
	}
	if changed {
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if row.Phase != updated.Phase {
			packFailed := pack != nil && updated.Phase == download.PhaseFailed
			if !packFailed {
				if err := NotifyObservation(ctx, tx, updated, work.Job.Args.Requester); err != nil {
					return err
				}
			}
			if updated.Phase == download.PhaseFailed {
				fromPolicy, err := work.policyFailure(ctx, tx, updated)
				if err != nil {
					return err
				}
				if packFailed && !fromPolicy {
					if err := work.startSeeding(ctx, tx, updated); err != nil {
						return err
					}
				}
				if work.Job.Args.TorrentTarget == "" {
					if err := work.ports.PlanFailedUsenetCleanup(ctx, tx, updated.ID, updated.Detail); err != nil {
						return err
					}
				}
			}
			if err := work.search.GrabEnded(ctx, tx, updated); err != nil {
				return err
			}
			if packFailed {
				if err := work.search.redownloadPack(ctx, tx, updated, valueOf(pack.Edges.TvPack.RequesterID)); err != nil {
					return err
				}
				if err := downloads.SettleTorrentPackClaims(ctx, tx, row.ID, updated.Detail); err != nil {
					return err
				}
				return NotifyObservation(ctx, tx, updated, work.Job.Args.Requester)
			}
			if err := work.search.Redownload(ctx, tx, updated, work.Job.Args.Requester); err != nil {
				return err
			}
		}
	}
	if action == "" {
		return nil
	}
	args := work.Job.Args
	args.Action = action
	_, err = work.search.enqueue(ctx, tx, args, delay)
	return err
}

// GrabEnded handles a TV Download that just failed or was abandoned. A
// failed grab blocklists its release (EVL-058), unless the failure is a
// configuration gap rather than a bad release or a download policy's,
// whose action parameters decide (DLD-057), and either way the season's
// holds covering its episodes are re-evaluated at once, so a Fallback hold
// replaces it without a new search (EVL-079).
func (app *Search) GrabEnded(ctx context.Context, tx *store.Tx, after *ent.Download) error {
	if after.Phase != download.PhaseFailed && after.Phase != download.PhaseAbandoned {
		return nil
	}
	if after.Phase == download.PhaseFailed && !slices.Contains(tvConfigurationFailures, after.Detail) && !slices.Contains(downloads.ReleaseNeutralFailures, after.Detail) {
		// A policy failure follows its own action parameters (DLD-057).
		_, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, after.ID, after.Detail)
		if err != nil {
			return err
		}
		block, err := downloads.BlocklistNativeFailure(ctx, tx, after.ID, after.Detail)
		if err != nil {
			return err
		}
		if !fromPolicy && block {
			if err := downloads.BlocklistDownload(ctx, tx, after, after.Detail, after.TorrentTarget != ""); err != nil {
				return err
			}
		}
	}
	return app.ResolveDownloadHolds(ctx, tx, after.ID)
}

// Redownload requests a redownload of the targets of a TV Download that
// failed for a reason other than a policy's (DLD-089 step 4); a policy fail
// follows its own search parameter. A failed replacement can redownload
// even if it was grabbed interactively.
func (app *Search) Redownload(ctx context.Context, tx *store.Tx, after *ent.Download, requester string) error {
	if after.Phase != download.PhaseFailed || slices.Contains(tvConfigurationFailures, after.Detail) {
		return nil
	}
	if _, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, after.ID, after.Detail); err != nil || fromPolicy {
		return err
	}
	if requester != "" {
		replacement, err := downloads.IsReplacement(ctx, tx, after.ID)
		if err != nil || !replacement {
			return err
		}
	}
	return downloads.RequestTargetRedownloads(ctx, app.db, tx, after.ID, time.Now().UTC())
}

// tvConfigurationFailures are failure details that say nothing about the
// release: a missing or misconfigured client, or an unreachable indexer.
var tvConfigurationFailures = []string{"submission_revalidation_refused", "protocol_unsupported", "nzb_fetch_unavailable", "torrent_fetch_unavailable",
	"downloader_settings_unverified"}

// ResolveDownloadHolds re-evaluates the TV holds covering a Download's
// target ItemSlots (EVL-079).
func (app *Search) ResolveDownloadHolds(ctx context.Context, tx *store.Tx, id string) error {
	targets, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id),
		downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded)).All(ctx)
	if err != nil {
		return err
	}
	slots := make([]int64, 0, len(targets))
	for _, target := range targets {
		slots = append(slots, target.ItemSlotID)
	}
	return app.ResolveItemSlotHolds(ctx, tx, slots...)
}

func PublishDownload(ctx context.Context, tx *store.Tx, row *ent.Download, action string) error {
	return store.PublishChange(ctx, tx, "activity", "tv_download", row.ID, action, row.Version)
}
