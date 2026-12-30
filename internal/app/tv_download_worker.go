package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// TV jobs use workArgs with a TVDownload ID as the target and no movie ID.
// Submit and observe run attempt.downloadTV. Import runs attempt.importTV,
// which places a journaled payload and records the library file.
const (
	tvSubmitAction  = workflow.TVSubmitAction
	tvObserveAction = workflow.TVObserveAction
	tvImportAction  = workflow.TVImportAction
)

// tvFileTimeout bounds a TV job that can hash or copy an episode, like library
// scans and backups. Import does both. Observe hashes a finished payload, and
// so does submit when the client already holds the download's marker.
const tvFileTimeout = workflow.TVFileTimeout

// tvFetchTimeout keeps the NZB fetch at the default job timeout. The indexer
// limiter reschedules a request whose slot is past the deadline and otherwise
// waits for it, which would hold the TV queue for up to tvFileTimeout.
const tvFetchTimeout = 30 * time.Second

// tvPlanRetryDelay spaces attempts to plan a finished payload that the catalog
// or root refused. Each attempt hashes the whole file.
const tvPlanRetryDelay = 5 * time.Minute

// tvDownloadSubject is the fence that every job for one TV download claims.
func tvDownloadSubject(id string) string { return workflow.TVDownloadSubject(id) }

// tvDownloader is the part of the NZBFast client that names a category.
// Observe finds the marker in every category.
type tvDownloader interface {
	VerifyForCategory(ctx context.Context, category, downloadRoot string) error
	AddForCategory(ctx context.Context, category, marker string, nzb []byte) (nzbfast.AddReceipt, error)
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
}

var _ tvDownloader = (*nzbfast.Client)(nil)

// tvObserver observes one TV download in its client.
type tvObserver interface {
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
}

// downloadTV advances one TV download. A row whose add intent is committed is
// only ever observed, so a lost response or a retried job cannot add it twice.
func (work attempt) downloadTV(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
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
	if row.TorrentTarget != "" || work.job.Args.TorrentTarget != "" {
		row, err = work.restoreTorrentTarget(ctx, row)
		if err != nil {
			return err
		}
		if work.job.Args.TorrentTarget != "" && work.job.Args.TorrentTarget != row.TorrentTarget {
			return work.blockClientSubmission(ctx, row)
		}
		// Jobs without a captured target use the one stored with the grab.
		work.job.Args.TorrentTarget = row.TorrentTarget
		return work.downloadTVTorrent(ctx, row)
	}
	if (row.UsenetTarget != "" && row.UsenetTarget != work.app.nzbfastTarget) ||
		(work.job.Args.UsenetTarget != "" && row.UsenetTarget != work.job.Args.UsenetTarget) {
		return work.blockClientSubmission(ctx, row)
	}
	client, ok := work.app.downloader.(tvDownloader)
	if !ok {
		return errors.New("the download client does not support TV")
	}
	if row.AddIntent {
		return work.observeTV(ctx, row, client)
	}
	return work.submitTV(ctx, row, client)
}

func (work attempt) submitTV(ctx context.Context, row *ent.Download, client tvDownloader) error {
	retry := func(detail string, delay time.Duration) error {
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseSubmitting, Detail: detail}, tvSubmitAction, delay)
	}
	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.app.downloadDir); err != nil {
		return retry("downloader_settings_unverified", observationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return retry("client_observation_unavailable", observationDelay)
	}
	if found.Phase != string(download.PhaseSubmissionUnknown) || found.Detail != "marker_absent" {
		// The client already has this marker, for example after a database
		// rollback. Spend the intent so that it is never added again.
		if row, err = work.claimTVIntent(ctx, row); err != nil {
			return err
		}
		return work.recordTVClient(ctx, row, found)
	}

	// TV releases are always managed, so the indexer's limits, proxy and
	// health apply. The payload fetch reads only these two fields.
	fetchCtx, cancel := context.WithTimeout(ctx, tvFetchTimeout)
	defer cancel()
	nzb, err := work.app.managed.FetchManagedPayload(fetchCtx, &ent.Download{ReleaseID: row.ReleaseID, NzbURL: row.NzbURL}, false)
	if err != nil {
		// River retries a fetch that ran out of time, as for other jobs.
		if fetchCtx.Err() != nil {
			return err
		}
		if detail := permanentTVFetchFailure(err); detail != "" {
			return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: detail}, "", 0)
		}
		delay := observationDelay
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			delay = max(delay, time.Until(upstream.RetryAt))
		}
		return retry("nzb_fetch_unavailable", delay)
	}
	reason, err := work.contentCheck(ctx, row, "tv", downloads.NZBFiles(nzb), dlclient.NZBFastAdapter{}.Caps())
	if err != nil {
		return err
	}
	if reason != "" {
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: reason}, "", 0)
	}

	if row, err = work.claimTVIntent(ctx, row); err != nil {
		return err
	}
	receipt, err := client.AddForCategory(ctx, nzbfast.TVCategory, row.ID, nzb)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "add_rejected"}, "", 0)
	case err != nil:
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "add_response_unknown"}, tvObserveAction, 0)
	case receipt.Held:
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseDuplicateHeld, Detail: "duplicate_acknowledged",
			HeldClientID: receipt.ClientID}, tvObserveAction, 0)
	default:
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseDownloading, Detail: "add_acknowledged",
			ClientID: receipt.ClientID}, tvObserveAction, 0)
	}
}

// permanentTVFetchFailure returns the failure detail for an error that no
// retry can clear, or "".
func permanentTVFetchFailure(err error) string {
	if errors.Is(err, managed.ErrTorrentClientUnavailable) {
		return "protocol_unsupported"
	}
	var upstream *acquisition.RequestError
	if errors.As(err, &upstream) && (upstream.Class == "auth" || upstream.Class == "definition") {
		return "nzb_fetch_unavailable"
	}
	// The indexer was deleted. Its ID is never reused.
	var missing *httpapi.Problem
	if errors.As(httpapi.ManagedProblem(err), &missing) && missing.Status == http.StatusNotFound {
		return "nzb_fetch_unavailable"
	}
	return ""
}

// claimTVIntent commits the download's only add request before the caller
// sends it.
func (work attempt) claimTVIntent(ctx context.Context, row *ent.Download) (*ent.Download, error) {
	var updated *ent.Download
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		var err error
		if updated, err = tx.ClaimTVAddIntent(ctx, row.ID, row.Version); err != nil {
			return err
		}
		if row.TorrentTarget == "" && updated.UsenetTarget == "" {
			if err := work.app.captureNZBFastTarget(ctx, tx, updated); err != nil {
				return err
			}
		}
		return publishTVDownload(ctx, tx, updated, "updated")
	})
	return updated, err
}

func (work attempt) observeTV(ctx context.Context, row *ent.Download, client tvObserver) error {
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
		return work.recordTV(ctx, row, store.TVObservation{Phase: phase, Detail: "client_observation_unavailable"}, tvObserveAction, observationDelay)
	}
	row, err = work.rememberObservedUsenetTarget(ctx, row, found)
	if err != nil {
		return err
	}
	if found.Detail != nzbfast.DetailEncrypted && (row.Phase == download.PhaseDownloading || row.Phase == download.PhaseImportBlocked) {
		updated, failure, err := work.applyDownloadPolicy(ctx, row, downloads.NZBFastPolicySubject("tv"), nil)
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
func (work attempt) recordTVClient(ctx context.Context, row *ent.Download, found nzbfast.Observation) error {
	next := store.TVObservation{Phase: download.Phase(found.Phase), Detail: found.Detail,
		ClientID: found.ClientID, HeldClientID: found.HeldID}
	switch next.Phase {
	case download.PhaseFailed:
		return work.recordTV(ctx, row, next, "", 0)
	case download.PhaseImporting:
		// Extraction and the processing hold come first (DLD-068, DLD-076).
		if handled, err := work.settleCompletion(ctx, row, found.Storage); handled {
			return err
		}
		return work.recordTVPayload(ctx, row, next, found.Storage)
	default:
		return work.recordTV(ctx, row, next, tvObserveAction, observationDelay)
	}
}

// recordTVPayload journals the import of a finished payload and hands it to
// the import worker. A payload that cannot be planned blocks the import.
func (work attempt) recordTVPayload(ctx context.Context, row *ent.Download, next store.TVObservation, storage string) error {
	payload, err := work.app.inspectTVImport(ctx, row, storage)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		next.Phase, next.Detail = download.PhaseImportBlocked, "unsafe_or_missing_payload"
		return work.recordTV(ctx, row, next, tvObserveAction, observationDelay)
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		journal, err := planTVImport(ctx, tx, payload)
		if err == nil {
			next.Journal = &journal
			return work.applyTV(ctx, tx, row, next, tvImportAction, 0)
		}
		detail := tvPlanRefusal(err)
		if detail == "" {
			return err
		}
		next.Phase, next.Detail = download.PhaseImportBlocked, detail
		return work.applyTV(ctx, tx, row, next, tvObserveAction, tvPlanRetryDelay)
	})
}

// tvPlanRefusal returns the workflow detail for a planner decision, or "" for
// any other error.
func tvPlanRefusal(err error) string {
	switch {
	case errors.Is(err, errTVImportMismatch):
		return "payload_mismatch"
	case errors.Is(err, errTVImportUnavailable):
		return "episode_unavailable"
	case errors.Is(err, errTVImportRoot):
		return "library_root_unavailable"
	case errors.Is(err, errTVImportName):
		return "library_path_unusable"
	default:
		return ""
	}
}

func (work attempt) recordTV(ctx context.Context, row *ent.Download, next store.TVObservation, action string, delay time.Duration) error {
	outage := work.app.usenetOutage(ctx, row, next.Detail)
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := rememberUsenetOutage(ctx, tx, row, outage); err != nil {
			return err
		}
		return work.applyTV(ctx, tx, row, next, action, delay)
	})
}

// applyTV commits the state change, its event and the follow-up job with the
// completion of the current job. A stale row rolls all of them back.
func (work attempt) applyTV(ctx context.Context, tx *store.Tx, row *ent.Download, next store.TVObservation, action string, delay time.Duration) error {
	updated, changed, err := tx.RecordTVObservation(ctx, row.ID, row.Version, next)
	if err != nil {
		return err
	}
	if changed {
		if err := publishTVDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if row.Phase != updated.Phase {
			if err := notifyTVObservation(ctx, tx, updated, work.job.Args.Requester); err != nil {
				return err
			}
			if updated.Phase == download.PhaseFailed {
				if err := work.tvPolicyFailed(ctx, tx, updated); err != nil {
					return err
				}
				if work.job.Args.TorrentTarget == "" {
					if err := work.app.planFailedUsenetCleanup(ctx, tx, updated.ID, updated.Detail); err != nil {
						return err
					}
				}
			}
			if err := work.app.tvGrabEnded(ctx, tx, updated); err != nil {
				return err
			}
			if err := work.app.tvRedownload(ctx, tx, updated, work.job.Args.Requester); err != nil {
				return err
			}
		}
	}
	if action == "" {
		return nil
	}
	args := work.job.Args
	args.Action = action
	_, err = work.app.enqueue(ctx, tx, args, delay)
	return err
}

// tvGrabEnded handles a TV Download that just failed or was abandoned. A
// failed grab blocklists its release (EVL-058), unless the failure is a
// configuration gap rather than a bad release or a download policy's,
// whose action parameters decide (DLD-057), and either way the season's
// holds covering its episodes are re-evaluated at once, so a Fallback hold
// replaces it without a new search (EVL-079).
func (app *App) tvGrabEnded(ctx context.Context, tx *store.Tx, after *ent.Download) error {
	if after.Phase != download.PhaseFailed && after.Phase != download.PhaseAbandoned {
		return nil
	}
	if after.Phase == download.PhaseFailed && !slices.Contains(tvConfigurationFailures, after.Detail) && !slices.Contains(downloads.ReleaseNeutralFailures, after.Detail) {
		// A policy failure follows its own action parameters (DLD-057).
		_, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, after.ID, after.Detail)
		if err != nil {
			return err
		}
		block, err := blocklistNativeFailure(ctx, tx, after.ID, after.Detail)
		if err != nil {
			return err
		}
		if !fromPolicy && block {
			if err := downloads.BlocklistDownload(ctx, tx, after, after.Detail, after.TorrentTarget != ""); err != nil {
				return err
			}
		}
	}
	return app.resolveDownloadHolds(ctx, tx, after.ID)
}

// tvRedownload requests a redownload of the targets of a TV Download that
// failed for a reason other than a policy's (DLD-089 step 4); a policy fail
// follows its own search parameter. Interactive grabs do not redownload, and
// a configuration gap is not the release's fault.
func (app *App) tvRedownload(ctx context.Context, tx *store.Tx, after *ent.Download, requester string) error {
	if after.Phase != download.PhaseFailed || requester != "" || slices.Contains(tvConfigurationFailures, after.Detail) {
		return nil
	}
	if _, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, after.ID, after.Detail); err != nil || fromPolicy {
		return err
	}
	return app.requestTargetRedownloads(ctx, tx, after.ID, time.Now().UTC())
}

// tvConfigurationFailures are failure details that say nothing about the
// release: a missing or misconfigured client, or an unreachable indexer.
var tvConfigurationFailures = []string{"protocol_unsupported", "nzb_fetch_unavailable", "torrent_fetch_unavailable",
	"downloader_settings_unverified"}

// resolveDownloadHolds re-evaluates the TV holds covering a Download's
// target ItemSlots (EVL-079).
func (app *App) resolveDownloadHolds(ctx context.Context, tx *store.Tx, id string) error {
	targets, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).All(ctx)
	if err != nil {
		return err
	}
	slots := make([]int64, 0, len(targets))
	for _, target := range targets {
		slots = append(slots, target.ItemSlotID)
	}
	return app.tvSearch().ResolveItemSlotHolds(ctx, tx, slots...)
}

func publishTVDownload(ctx context.Context, tx *store.Tx, row *ent.Download, action string) error {
	return publishChange(ctx, tx, "activity", "tv_download", row.ID, action, row.Version)
}
