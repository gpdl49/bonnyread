package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// authorizeTVPackGrabJob reads the season recommendation job behind a pack
// grab and checks, before any idempotency replay, that the caller requested
// it and can still search its placement. prepareTVPackGrabTx then checks the
// grab permission and evaluates the offer again.
func (app *App) authorizeTVPackGrabJob(ctx context.Context, tx *store.Tx, jobID string) (*rivertype.JobRow, error) {
	id, err := tvCatalogID(jobID)
	if err != nil {
		return nil, err
	}
	job, err := app.store.Queue.JobGetTx(ctx, tx.SQL, id)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil, tv.SeasonSearchNotFound()
	}
	if err != nil {
		return nil, err
	}
	var args workArgs
	if job.Kind != args.Kind() || json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != tvSeasonSearchAction {
		return nil, tv.SeasonSearchNotFound()
	}
	if err := app.tvSearch().AuthorizeSeasonSearchJob(ctx, tx.Catalog, args, requestPrincipal(ctx).UserID); err != nil {
		return nil, tvProblem(err)
	}
	return job, nil
}

// grabTVSeasonPack grabs a candidate of a season recommendation job: the
// pack becomes one Download whose targets are its gain episodes (D30,
// EVL-090), and its submission is queued in the same transaction. Grabbing
// the same candidate again replies with the same reservation.
func (app *App) grabTVSeasonPack(ctx context.Context, tx *store.Tx, job *rivertype.JobRow, candidateID string) (httpapi.Reply, error) {
	if time.Since(job.CreatedAt) > managed.IndexerSearchTTL {
		return httpapi.Reply{}, problem(http.StatusUnprocessableEntity, "search_expired", "Season search results have expired.")
	}
	if job.State != rivertype.JobStateCompleted {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "Season search results are unavailable.")
	}
	row, created, err := app.tvSearch().PreparePackGrabTx(ctx, tx, tv.PackRecommendationRef{
		JobID: job.ID, SearchCreatedAt: job.CreatedAt, ReleaseID: candidateID,
	}, requestPrincipal(ctx))
	if err != nil {
		return httpapi.Reply{}, tvProblem(tvPackGrabProblem(err))
	}
	if created {
		if err := tv.PublishDownload(ctx, tx, row, "created"); err != nil {
			return httpapi.Reply{}, err
		}
	}
	// A new pack, or one whose add was never committed, needs its submission
	// job. The job is unique by Download while it is active.
	if !row.AddIntent && !packSubmissionDone(row.Phase) {
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, tvPackArgs{GrabID: row.ID}, &river.InsertOpts{Metadata: jobOriginMetadata(ctx, tv.GrabPermission, row.ID)}); err != nil {
			return httpapi.Reply{}, err
		}
	}
	progress, err := tvPackJournalProgress(ctx, tx.Catalog, []*ent.Download{row})
	if err != nil {
		return httpapi.Reply{}, err
	}
	body, err := tvPackReservationBody(row, progress[row.ID])
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusAccepted, body)
}

func tvPackGrabProblem(err error) error {
	switch {
	case errors.Is(err, tv.ErrPackUnavailable):
		return problem(http.StatusNotFound, "not_found", "Season pack candidate not found.")
	case errors.Is(err, tv.ErrPackStale):
		return problem(http.StatusConflict, "conflict", "The season pack offer changed. Search the season again.")
	case errors.Is(err, tv.ErrPackRestored):
		return problem(http.StatusConflict, "conflict", "This season pack was restored without its release link.")
	case errors.Is(err, store.ErrTVSlotBusy):
		return problem(http.StatusConflict, "conflict", "Another download is active for an episode this pack would gain.")
	default:
		return tv.GrabClaimProblem(err)
	}
}
