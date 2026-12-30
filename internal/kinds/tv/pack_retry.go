package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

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
