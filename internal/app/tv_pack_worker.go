package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const tvPackQueue = "tv_pack"

// Jobs carry only the reservation ID. They have no public representation and
// are never created by searching or preparing a reservation.
type tvPackArgs struct {
	GrabID string `json:"grabId" river:"unique"`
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
		row, err := tx.Catalog.TVPackGrab.Get(ctx, id)
		if ent.IsNotFound(err) {
			return errTVPackUnavailable
		}
		if err != nil {
			return err
		}
		principal := requestPrincipal(ctx)
		if row.RequesterID != principal.UserID || principal.TOTPEnrolmentRequired {
			return errTVPackUnavailable
		}
		if _, err := authorizeTVPackGrab(ctx, tx.Catalog, row.TitleSlotID, row.RootFolderID); err != nil {
			return err
		}
		if row.NzbURL == "" {
			return errTVPackRestored
		}
		if packSubmissionDone(row.Phase) {
			return nil
		}
		if row.OfferSnapshot == nil && !row.AddIntent {
			return errTVPackStale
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
	row, err := readTVPackReservation(ctx, app.store.Catalog, job.Args.GrabID)
	if ent.IsNotFound(err) {
		return river.JobCancel(errTVPackUnavailable)
	}
	if err != nil {
		return err
	}
	if row.NzbURL == "" {
		return river.JobCancel(errTVPackRestored)
	}
	if packSubmissionDone(row.Phase) {
		return store.Complete(ctx, app.store, fence, job, func(*store.Tx) error { return nil })
	}
	client, ok := app.downloader.(tvDownloader)
	if !ok {
		return errors.New("TV pack submission requires NZBFast")
	}
	if row.AddIntent {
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
	return work.submit(ctx, row, client)
}

func (work tvPackAttempt) submit(ctx context.Context, row *ent.TVPackGrab, client tvDownloader) error {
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
		source, err = readIndexer(ctx, tx.Catalog, row.IndexerID)
		if err != nil {
			return err
		}
		return work.validate(ctx, tx, row, source)
	})
	if err != nil {
		return work.validationFailure(ctx, row, err)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, tvFetchTimeout)
	payload, err := work.app.fetchIndexerPayload(fetchCtx, source, row.NzbURL, false)
	cancel()
	if permanentTVFetchFailure(err) != "" {
		return work.record(ctx, row, tvpackgrab.PhaseFailed, nzbfast.Observation{Detail: "nzb_fetch_unavailable"}, false, 0)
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
	var claimed *ent.TVPackGrab
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		if err := currentIndexer(ctx, tx.Catalog, source); err != nil {
			return err
		}
		current, err := readTVPackReservation(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version || current.AddIntent {
			return store.ErrStaleClaim
		}
		if err := work.validate(ctx, tx, current, source); err != nil {
			return err
		}
		reserve, err := minimumFreeBytes(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if short, _ := evaluate.SpaceShortfall(space, row.ReleaseSizeBytes, reserve); short {
			return errMinimumFreeSpace
		}
		claimed, err = tx.Catalog.TVPackGrab.UpdateOneID(row.ID).
			Where(tvpackgrab.VersionEQ(row.Version), tvpackgrab.AddIntentEQ(false)).
			SetAddIntent(true).SetPhase(tvpackgrab.PhaseSubmissionUnknown).SetDetail("add_intent_persisted").AddVersion(1).Save(ctx)
		return err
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

func readTVPackReservation(ctx context.Context, catalog *ent.Client, id string) (*ent.TVPackGrab, error) {
	return catalog.TVPackGrab.Query().Where(tvpackgrab.IDEQ(id)).
		WithTargets(func(q *ent.TVPackGrabTargetQuery) { q.Order(tvpackgrabtarget.ByEpisode()) }).Only(ctx)
}

func (work tvPackAttempt) validate(ctx context.Context, tx *store.Tx, row *ent.TVPackGrab, source *ent.Indexer) error {
	offer := row.OfferSnapshot
	if offer == nil || offer.RootID != row.RootFolderID || offer.Path != row.PlacementPath ||
		offer.TitleSlotID != row.TitleSlotID || offer.SeasonID != row.SeasonID || offer.FullSeason != row.FullSeason ||
		!slices.EqualFunc(offer.Targets, row.Edges.Targets, func(a model.TVPackTarget, b *ent.TVPackGrabTarget) bool {
			return a.ItemSlotID == b.ItemSlotID && a.Episode == b.Episode && a.Gain == b.Gain
		}) {
		return errTVPackStale
	}
	groups, err := rootLibraryGroups(ctx, tx.Catalog, []string{row.RootFolderID})
	if err != nil {
		return err
	}
	ctx, err = currentTVPackPrincipal(ctx, tx.Catalog, row.RequesterID, httpapi.Target{Kind: httpapi.KindTV, LibraryGroups: groups})
	if err != nil {
		return err
	}
	return work.app.revalidateTVPackOffer(ctx, tx, row.TitleSlotID, row.SeasonID, source, model.Release{
		ID: row.ReleaseID, Title: row.ReleaseTitle, SizeBytes: row.ReleaseSizeBytes, Protocol: model.ProtocolUsenet,
		NZBURL: row.NzbURL, TVPack: offer,
	}, row.ID)
}

func (work tvPackAttempt) validationFailure(ctx context.Context, row *ent.TVPackGrab, err error) error {
	var refusal *httpapi.Problem
	switch {
	case errors.Is(err, errIndexerChanged):
		return work.retrySubmit(ctx, row, "indexer_settings_changed", observationDelay)
	case errors.Is(err, errMinimumFreeSpace):
		return work.retrySubmit(ctx, row, "download_space_insufficient", time.Minute)
	case errors.Is(err, errTVPackStale), errors.Is(err, errTVPackUnavailable),
		errors.Is(err, store.ErrTVMonitoringPathInvalid), errors.Is(err, store.ErrTVMonitoringRootUnavailable),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch),
		errors.Is(err, store.ErrTVMonitoringProfileUnavailable), errors.Is(err, store.ErrTVMonitoringSlotUnavailable),
		errors.As(err, &refusal) && refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError:
		return work.record(ctx, row, tvpackgrab.PhaseFailed, nzbfast.Observation{Detail: "submission_revalidation_refused"}, false, 0)
	default:
		return err
	}
}

func (work tvPackAttempt) retrySubmit(ctx context.Context, row *ent.TVPackGrab, detail string, delay time.Duration) error {
	return work.record(ctx, row, tvpackgrab.PhaseSubmitting, nzbfast.Observation{Detail: detail}, false, delay)
}

func packSubmissionDone(phase tvpackgrab.Phase) bool {
	return phase == tvpackgrab.PhasePayloadReady || phase == tvpackgrab.PhaseFailed
}

func (work tvPackAttempt) recordClient(ctx context.Context, row *ent.TVPackGrab, found nzbfast.Observation) error {
	var phase tvpackgrab.Phase
	switch found.Phase {
	case "importing":
		phase = tvpackgrab.PhasePayloadReady
	case "import_blocked":
		phase = tvpackgrab.PhasePayloadBlocked
	case "failed", "downloading", "duplicate_held", "submission_unknown":
		phase = tvpackgrab.Phase(found.Phase)
	default:
		found = nzbfast.Observation{Detail: "unexpected_client_observation"}
		phase = tvpackgrab.PhaseSubmissionUnknown
	}
	// Only identity and workflow state are retained. A settled payload is
	// reconsidered by a future import workflow using the same marker.
	return work.record(ctx, row, phase, found, true, observationDelay)
}

func (work tvPackAttempt) record(ctx context.Context, row *ent.TVPackGrab, phase tvpackgrab.Phase, found nzbfast.Observation, consumeIntent bool, delay time.Duration) error {
	update := func(tx *store.Tx) error {
		intent := row.AddIntent || consumeIntent
		clientID, heldID := row.ClientID, row.HeldClientID
		if found.ClientID != "" && found.ClientID != heldID {
			clientID = found.ClientID
		}
		if found.HeldID != "" {
			heldID = found.HeldID
		}
		if phase == row.Phase && found.Detail == row.Detail && intent == row.AddIntent &&
			clientID == row.ClientID && heldID == row.HeldClientID {
			return nil
		}
		return tx.Catalog.TVPackGrab.UpdateOneID(row.ID).Where(tvpackgrab.VersionEQ(row.Version)).
			SetPhase(phase).SetDetail(found.Detail).SetAddIntent(intent).
			SetClientID(clientID).SetHeldClientID(heldID).AddVersion(1).Exec(ctx)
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
