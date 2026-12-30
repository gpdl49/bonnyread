package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Scope is checked before looking up idempotency records, including on replay.
func (s *Search) AuthorizePackRetry(ctx context.Context, tx *store.Tx, id string, requester string) (*ent.Download, error) {
	row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, problem(http.StatusNotFound, "not_found", "TV pack reservation not found.")
		}
		return nil, err
	}
	pack := row.Edges.TvPack
	target, err := PackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
	if err != nil {
		return nil, err
	}
	operator, err := s.ReloadPackPrincipal(ctx, tx.Catalog, requester)
	if errors.Is(err, ErrPackUnavailable) {
		return nil, &access.ScopeDenied{Permission: ImportPermission, Detail: "TV pack recovery requires an active operator."}
	}
	if err != nil {
		return nil, err
	}
	check := func(target access.Target) error {
		if err := s.authorize(ctx, ImportPermission, target); err != nil {
			return err
		}
		return s.authorize(operator, ImportPermission, target)
	}
	if err := check(target); err != nil {
		return nil, err
	}
	slot, err := tx.Catalog.TitleSlot.Get(ctx, pack.TitleSlotID)
	if ent.IsNotFound(err) {
		return nil, packPlacementChanged()
	}
	if err != nil {
		return nil, err
	}
	if slot.RootFolderID != pack.RootFolderID {
		current, err := PackRootTarget(ctx, tx.Catalog, slot.RootFolderID)
		if err != nil {
			return nil, err
		}
		if err := check(current); err != nil {
			return nil, err
		}
	}
	if !foldedPackPlacement(pack) && (slot.RootFolderID != pack.RootFolderID || slot.Path != pack.PlacementPath) {
		return nil, packPlacementChanged()
	}
	if _, err := s.PackAuthority(ctx, tx.Catalog, pack, target); err != nil {
		var denied *access.ScopeDenied
		var p *Problem
		if errors.Is(err, ErrPackUnavailable) || errors.As(err, &denied) || errors.As(err, &p) && p.Status == http.StatusNotFound {
			return nil, problem(http.StatusConflict, "conflict", "The original requester no longer has access to this TV pack.")
		}
		return nil, err
	}
	return row, nil
}

func packPlacementChanged() error {
	return problem(http.StatusConflict, "conflict", "The TV pack's original placement changed.")
}

func (s *Search) RetryPackReservation(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, row *ent.Download, version int64) (downloads.PackRetryResult, error) {
	if row.Version != version {
		return downloads.PackRetryResult{}, problem(http.StatusPreconditionFailed, "precondition_failed", "The TV pack reservation changed since this version.")
	}
	if row.NzbURL == "" || !row.AddIntent || len(row.Edges.Targets) == 0 || !MatchesPackReservation(row) {
		return downloads.PackRetryResult{}, problem(http.StatusConflict, "conflict", "This reservation has no recoverable TV pack job.")
	}
	var args river.JobArgs
	switch row.Phase {
	case download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading, download.PhaseDuplicateHeld, download.PhaseImportBlocked:
		args = PackArgs{GrabID: row.ID, ObserveOnly: true}
	case download.PhaseImporting:
		if err := CheckPackPayload(row); err != nil {
			return downloads.PackRetryResult{}, problem(http.StatusConflict, "conflict", "This reservation lacks a verified TV pack payload identity.")
		}
		args = PackImportArgs{GrabID: row.ID}
	default:
		return downloads.PackRetryResult{}, problem(http.StatusConflict, "conflict", "This reservation has no recoverable TV pack job.")
	}
	result, err := tvcatalog.RetryTVPackJob(ctx, s.db, tx, row, args, PackArgs{}.Kind(), PackImportArgs{}.Kind())
	switch {
	case errors.Is(err, tvcatalog.ErrTVPackJobActive):
		return downloads.PackRetryResult{}, problem(http.StatusConflict, "conflict", "A TV pack job is still active for this reservation.")
	case errors.Is(err, tvcatalog.ErrTVPackVersionStale):
		return downloads.PackRetryResult{}, problem(http.StatusPreconditionFailed, "precondition_failed", "The TV pack reservation changed since this version.")
	case err != nil:
		return downloads.PackRetryResult{}, err
	}
	if row.Phase == download.PhaseImportBlocked && row.Detail == string(importpipeline.TransientExhausted) {
		if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(packRetryEvent).
			SetReason("operator_retry").SetData([]byte("{}")).Exec(ctx); err != nil {
			return downloads.PackRetryResult{}, err
		}
	}
	if err := audit.Record(identity.AuditRecord{
		Action: "tv_pack.retry", Outcome: auditevent.OutcomeOk, TargetType: "tv_pack_reservation", TargetID: row.ID,
		Diff: map[string]any{"rootId": row.Edges.TvPack.RootFolderID, "version": row.Version + 1,
			"jobId": strconv.FormatInt(result.ID, 10), "jobKind": args.Kind()},
	}); err != nil {
		return downloads.PackRetryResult{}, err
	}
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return downloads.PackRetryResult{}, err
	}
	return downloads.PackRetryResult{ID: id, Version: row.Version + 1}, nil
}

// recoverPackImports recreates a missing handoff and exposes an exhausted
// import for operator retry. River still owns rescue of running jobs.
func recoverPackImports(ctx context.Context, db *store.Store, job *rivertype.JobRow) error {
	ids, err := db.Catalog.Download.Query().Where(download.HasTvPack(),
		download.PhaseEQ(download.PhaseImporting), download.NzbURLNEQ("")).IDs(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := recoverPackImport(ctx, db, job, id); err != nil {
			failures = append(failures, fmt.Errorf("recover TV pack import %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func recoverPackImport(ctx context.Context, db *store.Store, job *rivertype.JobRow, id string) error {
	var discarded *rivertype.JobRow
	err := db.Transact(ctx, func(tx *store.Tx) error {
		row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil || CheckPackPayload(row) != nil {
			return err
		}
		newest, err := packImportJob(ctx, db, tx, id, false)
		if err != nil {
			return err
		}
		if newest != nil {
			discarded, err = discardedPackImport(ctx, db, tx, id, newest)
			return err
		}
		retry, err := readPackRetryClock(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		opts := PackImportArgs{}.InsertOpts()
		opts.ScheduledAt = retry.Next
		_, err = db.Queue.InsertTx(ctx, tx.SQL, PackImportArgs{GrabID: id}, &opts)
		return err
	})
	if err != nil || discarded == nil {
		return err
	}
	fence, err := db.ClaimIdle(ctx, packImportSubject(id), job)
	if errors.Is(err, store.ErrSubjectBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	return db.Transact(ctx, func(tx *store.Tx) error {
		if err := db.CheckFence(ctx, tx, fence, job); err != nil {
			return err
		}
		newest, err := packImportJob(ctx, db, tx, id, false)
		if err != nil || newest == nil || newest.ID != discarded.ID {
			return err
		}
		stranded, err := discardedPackImport(ctx, db, tx, id, newest)
		if err != nil || stranded == nil {
			return err
		}
		row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil || CheckPackPayload(row) != nil {
			return err
		}
		if _, err := settleRecordedPackTargets(ctx, tx, id); err != nil {
			return err
		}
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, row.Version, download.PhaseImporting,
			download.PhaseImportBlocked, func(update *ent.DownloadUpdateOne) { update.SetDetail(ImportRetriesExhausted) })
		if err != nil {
			return err
		}
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		return NotifyObservation(ctx, tx, updated, "")
	})
}

// As for episodes, only a discarded newest job with no live sibling has
// exhausted its attempts. A cancelled job was stopped on purpose.
func discardedPackImport(ctx context.Context, db *store.Store, tx *store.Tx, id string, newest *rivertype.JobRow) (*rivertype.JobRow, error) {
	if newest.State != rivertype.JobStateDiscarded {
		return nil, nil
	}
	live, err := packImportJob(ctx, db, tx, id, true)
	if err != nil || live != nil {
		return nil, err
	}
	return newest, nil
}

func packImportJob(ctx context.Context, db *store.Store, tx *store.Tx, id string, liveOnly bool) (*rivertype.JobRow, error) {
	query := river.NewJobListParams().Kinds(PackImportArgs{}.Kind()).First(1).
		OrderBy(river.JobListOrderByID, river.SortOrderDesc).
		Where(`args ->> 'grabId' = @id`, river.NamedArgs{"id": id})
	if liveOnly {
		query = query.Where("finalized_at IS NULL", nil)
	}
	result, err := db.Queue.JobListTx(ctx, tx.SQL, query)
	if err != nil || len(result.Jobs) == 0 {
		return nil, err
	}
	return result.Jobs[0], nil
}
