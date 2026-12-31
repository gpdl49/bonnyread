package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/riverqueue/river"
	"net/http"
	"time"

	"github.com/riverqueue/river/rivertype"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// authorizeTVPackGrabJob reads the season recommendation job behind a pack
// grab and checks, before any idempotency replay, that the caller requested
// it and can still search its placement. prepareTVPackGrabTx then checks the
// grab permission and evaluates the offer again.
func (s *Search) AuthorizePackGrabJob(ctx context.Context, tx *store.Tx, jobID, requester string) (*rivertype.JobRow, error) {
	id, err := ParseCatalogID(jobID)
	if err != nil {
		return nil, err
	}
	job, err := s.db.Queue.JobGetTx(ctx, tx.SQL, id)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil, SeasonSearchNotFound()
	}
	if err != nil {
		return nil, err
	}
	var args workflow.Args
	if job.Kind != args.Kind() || json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != workflow.TVSeasonSearchAction {
		return nil, SeasonSearchNotFound()
	}
	if err := s.AuthorizeSeasonSearchJob(ctx, tx.Catalog, args, requester); err != nil {
		return nil, err
	}
	return job, nil
}

// grabTVSeasonPack grabs a candidate of a season recommendation job: the
// pack becomes one Download whose targets are its gain episodes (D30,
// EVL-090), and its submission is queued in the same transaction. Grabbing
// the same candidate again replies with the same reservation.
func (s *Search) GrabSeasonPack(ctx context.Context, tx *store.Tx, job *rivertype.JobRow, candidateID string, principal access.Principal, origin func(context.Context, string, string) []byte) (downloads.PackReservation, error) {
	if time.Since(job.CreatedAt) > managed.IndexerSearchTTL {
		return downloads.PackReservation{}, problem(http.StatusUnprocessableEntity, "search_expired", "Season search results have expired.")
	}
	if job.State != rivertype.JobStateCompleted {
		return downloads.PackReservation{}, problem(http.StatusConflict, "conflict", "Season search results are unavailable.")
	}
	row, created, err := s.PreparePackGrabTx(ctx, tx, PackRecommendationRef{
		JobID: job.ID, SearchCreatedAt: job.CreatedAt, ReleaseID: candidateID,
	}, principal)
	if errors.Is(err, ErrPackTargetsChanged) || errors.Is(err, downloads.ErrPackPartialReplacement) {
		return downloads.PackReservation{}, workflow.CommitGrabRefusal(packGrabProblem(err))
	}
	if err != nil {
		return downloads.PackReservation{}, packGrabProblem(err)
	}
	if created {
		if err := PublishDownload(ctx, tx, row, "created"); err != nil {
			return downloads.PackReservation{}, err
		}
		if err := notifyPack(ctx, tx, row.ID, contract.Grabbed, principal.UserID); err != nil {
			return downloads.PackReservation{}, err
		}
	}
	// A new pack, or one whose add was never committed, needs its submission
	// job. The job is unique by Download while it is active.
	if !row.AddIntent && !PackSubmissionDone(row.Phase) {
		if _, err := s.enqueuePackSubmission(ctx, tx, row, false, origin(ctx, GrabPermission, row.ID)); err != nil {
			return downloads.PackReservation{}, err
		}
	}
	body, err := PackReservationView(ctx, tx.Catalog, row)
	if err != nil {
		return downloads.PackReservation{}, err
	}
	return body, nil
}

func packGrabProblem(err error) error {
	switch {
	case errors.Is(err, tvcatalog.ErrTVPackFilesChanged):
		return problem(http.StatusConflict, "conflict", tvcatalog.ErrTVPackFilesChanged.Error())
	case errors.Is(err, ErrPackUnavailable):
		return problem(http.StatusNotFound, "not_found", "Season pack candidate not found.")
	case errors.Is(err, ErrPackStale), errors.Is(err, ErrPackTargetsChanged):
		return problem(http.StatusConflict, "conflict", "The season pack offer changed. Search the season again.")
	case errors.Is(err, ErrPackRestored):
		return problem(http.StatusConflict, "conflict", "This season pack was restored without its release link.")
	case errors.Is(err, store.ErrTVSlotBusy):
		return problem(http.StatusConflict, "conflict", "Another download is active for an episode this pack would gain.")
	default:
		return GrabClaimProblem(err)
	}
}

func (s *Search) enqueuePackSubmission(ctx context.Context, tx *store.Tx, row *ent.Download, observe bool, metadata []byte) (*rivertype.JobRow, error) {
	if row.TorrentTarget != "" {
		action := workflow.TVSubmitAction
		if observe {
			action = workflow.TVObserveAction
		}
		args := workflow.Args{Action: action, Target: row.ID, Owner: s.owner(),
			TorrentTarget: row.TorrentTarget, Requester: valueOf(row.Edges.TvPack.RequesterID)}
		if metadata == nil {
			return s.enqueue(ctx, tx, args, 0)
		}
		return workflow.Enqueue(ctx, s.db, tx, args, 0, func(workflow.Args) []byte { return metadata })
	}
	result, err := s.db.Queue.InsertTx(ctx, tx.SQL, PackArgs{GrabID: row.ID, ObserveOnly: observe}, &river.InsertOpts{Metadata: metadata})
	if err != nil {
		return nil, err
	}
	return result.Job, nil
}
