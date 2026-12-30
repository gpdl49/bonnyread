package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const tvPackQueue = "tv_pack"

// Jobs have no public projection. Searches and reservation preparation
// do not enqueue them. Public recovery marks a job as observation-only.
type tvPackArgs struct {
	GrabID      string `json:"grabId" river:"unique"`
	ObserveOnly bool   `json:"observeOnly,omitempty"`
}

func (tvPackArgs) Kind() string { return "tv_pack_submission" }

func (tvPackArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: tvPackQueue, UniqueOpts: river.UniqueOpts{
		ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
			rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled},
	}}
}

// enqueueTVPackSubmission is the private handoff from an existing reservation.
// The same handoff can resume a full logical restore, which has no River jobs.
func (app *App) enqueueTVPackSubmission(ctx context.Context, id string) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := store.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return tv.ErrPackUnavailable
		}
		if err != nil {
			return err
		}
		pack := row.Edges.TvPack
		principal := requestPrincipal(ctx)
		// An automatic pack has no requester; grab authority alone suffices.
		if pack.RequesterID != nil && *pack.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return tv.ErrPackUnavailable
		}
		if _, err := app.tvSearch().AuthorizePackGrab(ctx, tx.Catalog, pack.TitleSlotID, pack.RootFolderID, requestPrincipal(ctx).UserID); err != nil {
			return err
		}
		if row.NzbURL == "" {
			return tv.ErrPackRestored
		}
		if packSubmissionDone(row.Phase) {
			return nil
		}
		if pack.OfferSnapshot == nil && !row.AddIntent {
			return tv.ErrPackStale
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, tvPackArgs{GrabID: id}, nil)
		return err
	})
}

type tvPackWorker struct {
	river.WorkerDefaults[tvPackArgs]
	app *App
}

type tvPackAttempt struct {
	app   *App
	job   *river.Job[tvPackArgs]
	fence store.Fence
}

func (worker *tvPackWorker) Work(ctx context.Context, job *river.Job[tvPackArgs]) error {
	app := worker.app
	fence, err := app.store.Claim(ctx, "tv_pack:"+job.Args.GrabID, job.JobRow)
	if err != nil {
		return err
	}
	work := tvPackAttempt{app: app, job: job, fence: fence}
	row, err := store.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(tv.ErrPackUnavailable)
	}
	if err != nil {
		return err
	}
	if row.NzbURL == "" {
		return river.JobCancel(tv.ErrPackRestored)
	}
	if packSubmissionDone(row.Phase) {
		return store.Complete(ctx, app.store, fence, job, func(*store.Tx) error { return nil })
	}
	if row.UsenetTarget != "" && row.UsenetTarget != app.nzbfastTarget {
		return waitForClientTarget(ctx, app.store, fence, job, func(tx *store.Tx) error {
			return recordBlockedSubmission(ctx, tx, row)
		})
	}
	client, ok := app.downloader.(tvDownloader)
	if !ok {
		return errors.New("TV pack submission requires NZBFast")
	}
	if row.AddIntent {
		if job.Args.ObserveOnly {
			if err := work.checkRecoveryObservation(ctx, row); err != nil {
				return err
			}
		}
		known := row.ClientID
		if known == "" {
			known = row.HeldClientID
		}
		found, err := client.Observe(ctx, row.ID, known)
		if err != nil {
			return work.record(ctx, row, row.Phase, nzbfast.Observation{Detail: "client_observation_unavailable"}, true, observationDelay)
		}
		return work.recordClient(ctx, row, found)
	}
	if job.Args.ObserveOnly {
		return river.JobCancel(tv.ErrPackStale)
	}
	return work.submit(ctx, row, client)
}

func (work tvPackAttempt) submit(ctx context.Context, row *ent.Download, client tvDownloader) error {
	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.app.downloadDir); err != nil {
		return work.retrySubmit(ctx, row, "downloader_settings_unverified", observationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return work.retrySubmit(ctx, row, "client_observation_unavailable", observationDelay)
	}
	if found.Phase != "submission_unknown" || found.Detail != "marker_absent" {
		// A restored database can predate the intent while NZBFast already
		// knows the marker. Commit the recovered intent and observation together.
		return work.recordClient(ctx, row, found)
	}

	var source *ent.Indexer
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		source, err = managed.ReadIndexer(ctx, tx.Catalog, valueOf(row.IndexerID))
		if err != nil {
			return httpapi.ManagedProblem(err)
		}
		return work.validate(ctx, tx, row, source)
	})
	if err != nil {
		return work.validationFailure(ctx, row, err)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, tvFetchTimeout)
	payload, err := work.app.managed.FetchIndexerPayload(fetchCtx, source, row.NzbURL, false)
	cancel()
	if tv.PermanentFetchFailure(err) != "" {
		return work.record(ctx, row, download.PhaseFailed, nzbfast.Observation{Detail: "nzb_fetch_unavailable"}, false, 0)
	}
	if err != nil {
		delay := observationDelay
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			if upstream.Class == "budget_denied" {
				return work.retrySubmit(ctx, row, "indexer_budget_denied", max(delay, time.Until(upstream.RetryAt)))
			}
			delay = max(delay, time.Until(upstream.RetryAt))
		}
		return work.retrySubmit(ctx, row, "nzb_fetch_unavailable", delay)
	}

	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.app.downloadDir); err != nil {
		return work.retrySubmit(ctx, row, "downloader_settings_unverified", observationDelay)
	}
	space := work.app.downloadSpace(ctx)
	var claimed *ent.Download
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		if err := managed.CurrentIndexer(ctx, tx.Catalog, source); err != nil {
			return err
		}
		current, err := store.ReadTVPack(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version || current.AddIntent {
			return store.ErrStaleClaim
		}
		if err := work.validate(ctx, tx, current, source); err != nil {
			return err
		}
		reserve, err := downloads.MinimumFreeBytes(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if short, _ := evaluate.SpaceShortfall(space, valueOf(row.ReleaseSizeBytes), reserve); short {
			return downloads.ErrMinimumFreeSpace
		}
		// The intent is claimed in submitting, as for an episode, so that
		// every client answer is an allowed transition (DLD-042).
		claimed, err = tvcatalog.ClaimTVAddIntent(ctx, tx, row.ID, row.Version)
		if err != nil {
			return err
		}
		if claimed.UsenetTarget == "" {
			if err := work.app.captureNZBFastTarget(ctx, tx, claimed); err != nil {
				return err
			}
		}
		claimed.Edges = current.Edges
		return tv.PublishDownload(ctx, tx, claimed, "updated")
	})
	if err != nil {
		return work.validationFailure(ctx, row, err)
	}
	// This is the only path to AddForCategory. Even a crash between the
	// intent commit and the send leaves the reservation observation-only.
	if err := ctx.Err(); err != nil {
		return err
	}
	receipt, err := client.AddForCategory(ctx, nzbfast.TVCategory, claimed.ID, payload)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.recordClient(ctx, claimed, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"})
	case err != nil:
		return work.recordClient(ctx, claimed, nzbfast.Observation{Phase: "submission_unknown", Detail: "add_response_unknown"})
	case receipt.Held:
		return work.recordClient(ctx, claimed, nzbfast.Observation{Phase: "duplicate_held", Detail: "duplicate_acknowledged", HeldID: receipt.ClientID})
	default:
		return work.recordClient(ctx, claimed, nzbfast.Observation{Phase: "downloading", Detail: "add_acknowledged", ClientID: receipt.ClientID})
	}
}

func (work tvPackAttempt) validate(ctx context.Context, tx *store.Tx, row *ent.Download, source *ent.Indexer) error {
	if !matchesPackReservation(row) {
		return tv.ErrPackStale
	}
	pack := row.Edges.TvPack
	groups, err := identity.RootLibraryGroups(ctx, tx.Catalog, []string{pack.RootFolderID})
	if err != nil {
		return err
	}
	ctx, err = work.app.tvSearch().PackAuthority(ctx, tx.Catalog, pack, access.Target{Kind: access.KindTV, LibraryGroups: groups})
	if err != nil {
		return err
	}
	return work.app.tvSearch().RevalidatePackOffer(ctx, tx, pack.TitleSlotID, pack.SeasonID, source, model.Release{
		ID: row.ReleaseID, Title: row.ReleaseTitle, SizeBytes: valueOf(row.ReleaseSizeBytes), Protocol: model.ProtocolUsenet,
		NZBURL: row.NzbURL, TVPack: pack.OfferSnapshot,
	}, row.ID)
}

func (work tvPackAttempt) validationFailure(ctx context.Context, row *ent.Download, err error) error {
	var refusal *httpapi.Problem
	switch {
	case errors.Is(err, managed.ErrIndexerChanged):
		return work.retrySubmit(ctx, row, "indexer_settings_changed", observationDelay)
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return work.retrySubmit(ctx, row, "download_space_insufficient", time.Minute)
	case errors.Is(err, tv.ErrPackStale), errors.Is(err, tv.ErrPackUnavailable),
		errors.Is(err, store.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch),
		errors.Is(err, store.ErrTVMonitoringProfileUnavailable), errors.Is(err, store.ErrTVMonitoringSlotUnavailable),
		errors.As(tvProblem(err), &refusal) && refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError:
		return work.record(ctx, row, download.PhaseFailed, nzbfast.Observation{Detail: "submission_revalidation_refused"}, false, 0)
	default:
		return err
	}
}

func (work tvPackAttempt) retrySubmit(ctx context.Context, row *ent.Download, detail string, delay time.Duration) error {
	return work.record(ctx, row, download.PhaseSubmitting, nzbfast.Observation{Detail: detail}, false, delay)
}

// packSubmissionDone reports whether the submission worker has nothing
// left to do: the payload is settled for import, or the Download ended.
func packSubmissionDone(phase download.Phase) bool {
	return phase == download.PhaseImporting || downloadrow.DownloadTerminal(phase)
}

func (work tvPackAttempt) recordClient(ctx context.Context, row *ent.Download, found nzbfast.Observation) error {
	var phase download.Phase
	switch found.Phase {
	case "importing", "import_blocked", "failed", "downloading", "duplicate_held", "submission_unknown":
		phase = download.Phase(found.Phase)
	default:
		found = nzbfast.Observation{Detail: "unexpected_client_observation"}
		phase = download.PhaseSubmissionUnknown
	}
	// Only identity and workflow state are retained. A settled payload is
	// reconsidered by the pack import workflow using the same marker.
	return work.record(ctx, row, phase, found, true, observationDelay)
}

// record writes an observation through the Download's compare-and-swap
// (DLD-043). A client answer that DLD-042 does not allow from the current
// phase, such as a duplicate hold reported while the submission is still
// unconfirmed, keeps the phase and records only the detail and identity.
func (work tvPackAttempt) record(ctx context.Context, row *ent.Download, phase download.Phase, found nzbfast.Observation, consumeIntent bool, delay time.Duration) error {
	if phase != row.Phase && !downloadrow.DownloadPhaseAllowed(row.Phase, phase) {
		phase = row.Phase
	}
	outage := work.app.usenetOutage(ctx, row, found.Detail)
	update := func(tx *store.Tx) error {
		if err := rememberUsenetOutage(ctx, tx, row, outage); err != nil {
			return err
		}
		intent := row.AddIntent || consumeIntent
		clientID, heldID := row.ClientID, row.HeldClientID
		if found.ClientID != "" && found.ClientID != heldID {
			clientID = found.ClientID
		}
		if found.HeldID != "" {
			heldID = found.HeldID
		}
		usenetTarget := row.UsenetTarget
		if usenetTarget == "" && found.HasExactMarker() {
			usenetTarget = work.app.nzbfastTarget
		}
		if phase == row.Phase && found.Detail == row.Detail && intent == row.AddIntent &&
			clientID == row.ClientID && heldID == row.HeldClientID && usenetTarget == row.UsenetTarget {
			return nil
		}
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, phase, func(update *ent.DownloadUpdateOne) {
			update.SetDetail(found.Detail).SetAddIntent(intent).SetClientID(clientID).SetHeldClientID(heldID)
			if usenetTarget != row.UsenetTarget {
				update.SetUsenetTarget(usenetTarget)
			}
		})
		if err != nil {
			return err
		}
		if err := handOffTVPackImport(ctx, tx, work.app.store, row, updated); err != nil {
			return err
		}
		if err := tv.PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		return work.packEnded(ctx, tx, row, updated)
	}
	if delay == 0 || packSubmissionDone(phase) {
		return store.Complete(ctx, work.app.store, work.fence, work.job, update)
	}
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		return update(tx)
	})
	if err != nil {
		return err
	}
	// River rescues a running job even if the process died before snoozing.
	return river.JobSnooze(delay)
}

// handOffTVPackImport queues the pack's import in the transaction that
// records its settled payload (D30): an observation that moves the Download
// to importing under its own client identity starts the import worker. The
// import job is unique by Download, so a repeated observation adds nothing.
func handOffTVPackImport(ctx context.Context, tx *store.Tx, s *store.Store, before, updated *ent.Download) error {
	if updated.Phase != download.PhaseImporting || before.Phase == download.PhaseImporting {
		return nil
	}
	updated.Edges.TvPack = before.Edges.TvPack
	if checkTVPackPayload(updated) != nil {
		return nil
	}
	_, err := s.Queue.InsertTx(ctx, tx.SQL, tvPackImportArgs{GrabID: updated.ID}, nil)
	return err
}

// packEnded handles a pack Download that just failed or ended, like a failed
// episode grab: NZBFast removal (DLD-104), the release blocklisted unless the
// failure says nothing about it (EVL-058), and the season's holds
// re-evaluated (EVL-079). A refused revalidation means the offer changed,
// not that the release is bad.
func (work tvPackAttempt) packEnded(ctx context.Context, tx *store.Tx, before, after *ent.Download) error {
	if before.Phase == after.Phase || !downloadrow.DownloadTerminal(after.Phase) {
		return nil
	}
	app := work.app
	if after.Phase == download.PhaseFailed {
		if after.Detail == nzbfast.DetailEncrypted {
			return app.failLockedTVPack(ctx, tx, after, valueOf(before.Edges.TvPack.RequesterID))
		}
		if err := app.planFailedUsenetCleanup(ctx, tx, after.ID, after.Detail); err != nil {
			return err
		}
	}
	if after.Detail == "submission_revalidation_refused" {
		return app.tvSearch().ResolveDownloadHolds(ctx, tx, after.ID)
	}
	return app.tvSearch().GrabEnded(ctx, tx, after)
}

// Packs re-evaluate existing holds on failure. V10 adds fresh pack searches.
func (app *App) failLockedTVPack(ctx context.Context, tx *store.Tx, row *ent.Download, requester string) error {
	if err := app.failDownload(ctx, tx, row, downloads.FailureClient{}, row.Detail, policy.ActionParams{Blocklist: true}); err != nil {
		return err
	}
	if err := app.planFailedUsenetCleanup(ctx, tx, row.ID, row.Detail); err != nil {
		return err
	}
	if err := tv.NotifyObservation(ctx, tx, row, requester); err != nil {
		return err
	}
	return app.tvSearch().GrabEnded(ctx, tx, row)
}
