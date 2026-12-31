package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const tvPackQueue = "tv_pack"

// Jobs have no public projection. Searches and reservation preparation
// do not enqueue them. Public recovery marks a job as observation-only.
type PackArgs struct {
	GrabID      string `json:"grabId" river:"unique"`
	ObserveOnly bool   `json:"observeOnly,omitempty"`
}

func (PackArgs) Kind() string { return "tv_pack_submission" }

func (PackArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: tvPackQueue, UniqueOpts: river.UniqueOpts{
		ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
			rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled},
	}}
}

// EnqueueSubmission is the private handoff from an existing reservation.
// The same handoff can resume a full logical restore, which has no River jobs.
func (app *Packs) EnqueueSubmission(ctx context.Context, id string, principal access.Principal) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return ErrPackUnavailable
		}
		if err != nil {
			return err
		}
		pack := row.Edges.TvPack
		// An automatic pack has no requester; grab authority alone suffices.
		if pack.RequesterID != nil && *pack.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return ErrPackUnavailable
		}
		if _, err := app.search.AuthorizePackGrab(ctx, tx.Catalog, pack.TitleSlotID, pack.RootFolderID, principal.UserID); err != nil {
			return err
		}
		if row.NzbURL == "" {
			return ErrPackRestored
		}
		if PackSubmissionDone(row.Phase) {
			return nil
		}
		if pack.OfferSnapshot == nil && !row.AddIntent {
			return ErrPackStale
		}
		_, err = app.search.enqueuePackSubmission(ctx, tx, row, row.AddIntent, nil)
		return err
	})
}

type PackWorker struct {
	river.WorkerDefaults[PackArgs]
	service func() *Packs
}

type packAttempt struct {
	app   *Packs
	job   *river.Job[PackArgs]
	fence store.Fence
}

func (worker *PackWorker) Work(ctx context.Context, job *river.Job[PackArgs]) error {
	app := worker.service()
	fence, err := app.store.ClaimIdle(ctx, workflow.PackSubmissionSubject(job.Args.GrabID), job.JobRow)
	if errors.Is(err, store.ErrSubjectBusy) {
		return river.JobSnooze(workflow.ObservationDelay)
	}
	if err != nil {
		return err
	}
	work := packAttempt{app: app, job: job, fence: fence}
	row, err := downloadrow.ReadTVPack(ctx, app.store.Catalog, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(ErrPackUnavailable)
	}
	if err != nil {
		return err
	}
	if row.NzbURL == "" {
		return river.JobCancel(ErrPackRestored)
	}
	if PackSubmissionDone(row.Phase) {
		return store.Complete(ctx, app.store, fence, job, func(*store.Tx) error { return nil })
	}
	if row.TorrentTarget != "" {
		if job.Args.ObserveOnly {
			if err := work.checkRecoveryObservation(ctx, row); err != nil {
				return err
			}
		}
		return store.Complete(ctx, app.store, fence, job, func(tx *store.Tx) error {
			_, err := app.search.enqueuePackSubmission(ctx, tx, row, row.AddIntent, nil)
			return err
		})
	}
	if row.UsenetTarget != "" && row.UsenetTarget != app.runtime.UsenetTarget {
		return workflow.WaitForClientTarget(ctx, app.store, fence, job, func(tx *store.Tx) error {
			return app.ports.RecordBlockedSubmission(ctx, tx, row)
		})
	}
	client, ok := app.runtime.Downloader.(UsenetClient)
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
			return work.record(ctx, row, row.Phase, nzbfast.Observation{Detail: "client_observation_unavailable"}, true, workflow.ObservationDelay)
		}
		return work.recordClient(ctx, row, found)
	}
	if job.Args.ObserveOnly {
		return river.JobCancel(ErrPackStale)
	}
	return work.submit(ctx, row, client)
}

func (work packAttempt) submit(ctx context.Context, row *ent.Download, client UsenetClient) error {
	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.app.runtime.DownloadDir); err != nil {
		return work.retrySubmit(ctx, row, "downloader_settings_unverified", workflow.ObservationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return work.retrySubmit(ctx, row, "client_observation_unavailable", workflow.ObservationDelay)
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
			return work.app.ports.IndexerProblem(err)
		}
		return work.validate(ctx, tx, row, source)
	})
	if err != nil {
		return work.validationFailure(ctx, row, err)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
	payload, err := work.app.ports.FetchIndexerPayload(fetchCtx, source, row.NzbURL, false)
	cancel()
	if detail := PermanentFetchFailure(err); detail != "" {
		if detail != downloads.DetailReleaseUnavailable {
			detail = "nzb_fetch_unavailable"
		}
		return work.record(ctx, row, download.PhaseFailed, nzbfast.Observation{Detail: detail}, false, 0)
	}
	if err != nil {
		delay := workflow.ObservationDelay
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			if upstream.Class == "budget_denied" {
				return work.retrySubmit(ctx, row, "indexer_budget_denied", max(delay, time.Until(upstream.RetryAt)))
			}
			delay = max(delay, time.Until(upstream.RetryAt))
		}
		return work.retrySubmit(ctx, row, "nzb_fetch_unavailable", delay)
	}

	if err := client.VerifyForCategory(ctx, nzbfast.TVCategory, work.app.runtime.DownloadDir); err != nil {
		return work.retrySubmit(ctx, row, "downloader_settings_unverified", workflow.ObservationDelay)
	}
	space := work.app.ports.DownloadSpace(ctx)
	var claimed *ent.Download
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		if err := managed.CurrentIndexer(ctx, tx.Catalog, source); err != nil {
			return err
		}
		current, err := downloadrow.ReadTVPack(ctx, tx.Catalog, row.ID)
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
			if err := work.app.ports.CaptureUsenetTarget(ctx, tx, claimed); err != nil {
				return err
			}
		}
		claimed.Edges = current.Edges
		return PublishDownload(ctx, tx, claimed, "updated")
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

func (work packAttempt) validate(ctx context.Context, tx *store.Tx, row *ent.Download, source *ent.Indexer) error {
	return work.app.search.validatePackSubmission(ctx, tx, row, source)
}

func (s *Search) validatePackSubmission(ctx context.Context, tx *store.Tx, row *ent.Download, source *ent.Indexer) error {
	if !MatchesPackReservation(row) {
		return ErrPackStale
	}
	pack := row.Edges.TvPack
	groups, err := identity.RootLibraryGroups(ctx, tx.Catalog, []string{pack.RootFolderID})
	if err != nil {
		return err
	}
	ctx, err = s.PackAuthority(ctx, tx.Catalog, pack, access.Target{Kind: access.KindTV, LibraryGroups: groups})
	if err != nil {
		return err
	}
	return s.RevalidatePackOffer(ctx, tx, pack.TitleSlotID, pack.SeasonID, source, model.Release{
		ID: row.ReleaseID, Title: row.ReleaseTitle, SizeBytes: valueOf(row.ReleaseSizeBytes), Protocol: packProtocol(row),
		NZBURL: row.NzbURL, Metadata: row.ReleaseMetadata, TVPack: pack.OfferSnapshot,
	}, row.ID)
}

func (work packAttempt) validationFailure(ctx context.Context, row *ent.Download, err error) error {
	switch {
	case errors.Is(err, managed.ErrIndexerChanged):
		return work.retrySubmit(ctx, row, "indexer_settings_changed", workflow.ObservationDelay)
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return work.retrySubmit(ctx, row, "download_space_insufficient", time.Minute)
	case errors.Is(err, ErrPackStale), errors.Is(err, ErrPackUnavailable),
		errors.Is(err, model.ErrTVMonitoringPathInvalid), errors.Is(err, model.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch),
		errors.Is(err, model.ErrTVMonitoringProfileUnavailable), errors.Is(err, model.ErrTVMonitoringSlotUnavailable),
		work.app.ports.ValidationRefused(err):
		return work.record(ctx, row, download.PhaseFailed, nzbfast.Observation{Detail: "submission_revalidation_refused"}, false, 0)
	default:
		return err
	}
}

func (work packAttempt) retrySubmit(ctx context.Context, row *ent.Download, detail string, delay time.Duration) error {
	return work.record(ctx, row, download.PhaseSubmitting, nzbfast.Observation{Detail: detail}, false, delay)
}

// PackSubmissionDone reports whether the submission worker has nothing
// left to do: the payload is settled for import, or the Download ended.
func PackSubmissionDone(phase download.Phase) bool {
	return phase == download.PhaseImporting || downloadrow.DownloadTerminal(phase)
}

func (work packAttempt) recordClient(ctx context.Context, row *ent.Download, found nzbfast.Observation) error {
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
	return work.record(ctx, row, phase, found, true, workflow.ObservationDelay)
}

// record writes an observation through the Download's compare-and-swap
// (DLD-043). A client answer that DLD-042 does not allow from the current
// phase, such as a duplicate hold reported while the submission is still
// unconfirmed, keeps the phase and records only the detail and identity.
func (work packAttempt) record(ctx context.Context, row *ent.Download, phase download.Phase, found nzbfast.Observation, consumeIntent bool, delay time.Duration) error {
	if phase != row.Phase && !downloadrow.DownloadPhaseAllowed(row.Phase, phase) {
		phase = row.Phase
	}
	outage := work.app.ports.UsenetOutage(ctx, row, found.Detail)
	update := func(tx *store.Tx) error {
		if err := work.app.ports.RememberUsenetOutage(ctx, tx, row, outage); err != nil {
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
			usenetTarget = work.app.runtime.UsenetTarget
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
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if (updated.Phase == download.PhaseImportBlocked && row.Detail != updated.Detail) || row.Phase != updated.Phase {
			if err := NotifyObservation(ctx, tx, updated, ""); err != nil {
				return err
			}
		}
		return work.packEnded(ctx, tx, row, updated)
	}
	if delay == 0 || PackSubmissionDone(phase) {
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
	if CheckPackPayload(updated) != nil {
		return nil
	}
	_, err := s.Queue.InsertTx(ctx, tx.SQL, PackImportArgs{GrabID: updated.ID}, nil)
	return err
}

// packEnded handles a pack Download that just failed or ended, like a failed
// episode grab: NZBFast removal (DLD-104), the release blocklisted unless the
// failure says nothing about it (EVL-058), and the season's holds
// re-evaluated (EVL-079). A refused revalidation means the offer changed,
// not that the release is bad.
func (work packAttempt) packEnded(ctx context.Context, tx *store.Tx, before, after *ent.Download) error {
	if before.Phase == after.Phase || !downloadrow.DownloadTerminal(after.Phase) {
		return nil
	}
	app := work.app
	if after.Phase == download.PhaseFailed {
		if after.Detail == nzbfast.DetailEncrypted {
			return app.failLockedTVPack(ctx, tx, after, valueOf(before.Edges.TvPack.RequesterID))
		}
		if err := app.ports.PlanFailedUsenetCleanup(ctx, tx, after.ID, after.Detail); err != nil {
			return err
		}
	}
	if after.Detail == "submission_revalidation_refused" {
		return app.search.ResolveDownloadHolds(ctx, tx, after.ID)
	}
	if err := app.search.GrabEnded(ctx, tx, after); err != nil {
		return err
	}
	if after.Phase == download.PhaseFailed {
		requester := valueOf(before.Edges.TvPack.RequesterID)
		return app.search.redownloadPack(ctx, tx, after, requester)
	}
	return nil
}

func (app *Packs) failLockedTVPack(ctx context.Context, tx *store.Tx, row *ent.Download, requester string) error {
	if err := app.ports.FailDownload(ctx, tx, row, downloads.FailureClient{}, row.Detail, policy.ActionParams{Blocklist: true}); err != nil {
		return err
	}
	if err := app.ports.PlanFailedUsenetCleanup(ctx, tx, row.ID, row.Detail); err != nil {
		return err
	}
	if err := app.search.GrabEnded(ctx, tx, row); err != nil {
		return err
	}
	return app.search.redownloadPack(ctx, tx, row, requester)
}

// redownloadPack uses the episode lane and the same eligibility as its dispatcher.
func (s *Search) redownloadPack(ctx context.Context, tx *store.Tx, row *ent.Download, requester string) error {
	if slices.Contains(tvConfigurationFailures, row.Detail) {
		return nil
	}
	if row.Detail != nzbfast.DetailEncrypted {
		if _, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, row.ID, row.Detail); err != nil || fromPolicy {
			return err
		}
	}
	if requester != "" {
		replacement, err := downloads.IsReplacement(ctx, tx, row.ID)
		if err != nil || !replacement {
			return err
		}
	}
	return s.requestPackRedownloads(ctx, tx, row, "")
}

func (s *Search) requestPackRedownloads(ctx context.Context, tx *store.Tx, row *ent.Download, rejectedReason string) error {
	wantedAt := s.clock()
	return downloads.RequestTargetRedownloads(ctx, s.db, tx, row.ID, time.Now().UTC(), func(target *ent.DownloadTarget) (bool, error) {
		if target.Outcome == downloadtarget.OutcomeRejected && (rejectedReason == "" || valueOf(target.Reason) != rejectedReason) {
			return false, nil
		}
		query := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(target.ItemSlotID))
		WithSearchSlot(query)
		slot, err := query.Only(ctx)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return s.episodeSearchWanted(ctx, tx.Catalog, slot, wantedAt, false)
	})
}

// An observation retry can outlive the authorization and placement that
// allowed it to be queued. Recheck them without entering the add path.
func (work packAttempt) checkRecoveryObservation(ctx context.Context, row *ent.Download) error {
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		current, err := downloadrow.ReadTVPack(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version || !current.AddIntent || !MatchesPackReservation(current) {
			return store.ErrStaleClaim
		}
		pack := current.Edges.TvPack
		slot, err := tx.Catalog.TitleSlot.Get(ctx, pack.TitleSlotID)
		if err != nil {
			return err
		}
		if !foldedPackPlacement(pack) && (slot.RootFolderID != pack.RootFolderID || slot.Path != pack.PlacementPath) {
			return river.JobCancel(ErrPackStale)
		}
		target, err := PackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
		if err != nil {
			return err
		}
		_, err = work.app.search.PackAuthority(ctx, tx.Catalog, pack, target)
		return err
	})
}

func PackRootTarget(ctx context.Context, catalog *ent.Client, root string) (access.Target, error) {
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{root})
	return access.Target{Kind: access.KindTV, LibraryGroups: groups}, err
}
