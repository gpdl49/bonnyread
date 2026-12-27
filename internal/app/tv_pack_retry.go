package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
)

// Scope is checked before looking up idempotency records, including on replay.
func authorizeTVPackRetry(ctx context.Context, tx *store.Tx, id string) (*ent.Download, error) {
	row, err := store.ReadTVPack(ctx, tx.Catalog, id)
	if err != nil {
		return nil, notFound(err, "TV pack reservation not found.")
	}
	pack := row.Edges.TvPack
	target, err := tvPackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
	if err != nil {
		return nil, err
	}
	operator, err := reloadTVPackPrincipal(ctx, tx.Catalog, requestPrincipal(ctx).UserID)
	if errors.Is(err, errTVPackUnavailable) {
		return nil, &scopeDenied{permission: tvImportPermission, detail: "TV pack recovery requires an active operator."}
	}
	if err != nil {
		return nil, err
	}
	check := func(target httpapi.Target) error {
		if err := authorizeTarget(ctx, tvImportPermission, target); err != nil {
			return err
		}
		return authorizeTarget(operator, tvImportPermission, target)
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
		current, err := tvPackRootTarget(ctx, tx.Catalog, slot.RootFolderID)
		if err != nil {
			return nil, err
		}
		if err := check(current); err != nil {
			return nil, err
		}
	}
	if slot.RootFolderID != pack.RootFolderID || slot.Path != pack.PlacementPath {
		return nil, packPlacementChanged()
	}
	if _, err := currentTVPackPrincipal(ctx, tx.Catalog, pack.RequesterID, target); err != nil {
		var denied *scopeDenied
		var p *httpapi.Problem
		if errors.Is(err, errTVPackUnavailable) || errors.As(err, &denied) || errors.As(err, &p) && p.Status == http.StatusNotFound {
			return nil, problem(http.StatusConflict, "conflict", "The original requester no longer has access to this TV pack.")
		}
		return nil, err
	}
	return row, nil
}

func tvPackRootTarget(ctx context.Context, catalog *ent.Client, root string) (httpapi.Target, error) {
	groups, err := rootLibraryGroups(ctx, catalog, []string{root})
	return httpapi.Target{Kind: httpapi.KindTV, LibraryGroups: groups}, err
}

func packPlacementChanged() error {
	return problem(http.StatusConflict, "conflict", "The TV pack's original placement changed.")
}

func (app *App) retryTVPackReservation(ctx context.Context, tx *store.Tx, audit *auditLog, row *ent.Download, version int64) (httpapi.Reply, error) {
	if row.Version != version {
		return httpapi.Reply{}, problem(http.StatusPreconditionFailed, "precondition_failed", "The TV pack reservation changed since this version.")
	}
	if row.NzbURL == "" || !row.AddIntent || len(row.Edges.Targets) == 0 || !matchesPackReservation(row) {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This reservation has no recoverable TV pack job.")
	}
	var args river.JobArgs
	switch row.Phase {
	case download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading, download.PhaseDuplicateHeld, download.PhaseImportBlocked:
		args = tvPackArgs{GrabID: row.ID, ObserveOnly: true}
	case download.PhaseImporting:
		if err := checkTVPackPayload(row); err != nil {
			return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This reservation lacks a verified TV pack payload identity.")
		}
		args = tvPackImportArgs{GrabID: row.ID}
	default:
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This reservation has no recoverable TV pack job.")
	}
	result, err := app.store.RetryTVPackJob(ctx, tx, row, args, tvPackArgs{}.Kind(), tvPackImportArgs{}.Kind())
	switch {
	case errors.Is(err, store.ErrTVPackJobActive):
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "A TV pack job is still active for this reservation.")
	case errors.Is(err, store.ErrTVPackVersionStale):
		return httpapi.Reply{}, problem(http.StatusPreconditionFailed, "precondition_failed", "The TV pack reservation changed since this version.")
	case err != nil:
		return httpapi.Reply{}, err
	}
	if err := audit.record(auditRecord{
		action: "tv_pack.retry", outcome: auditevent.OutcomeOk, targetType: "tv_pack_reservation", targetID: row.ID,
		diff: map[string]any{"rootId": row.Edges.TvPack.RootFolderID, "version": row.Version + 1,
			"jobId": strconv.FormatInt(result.ID, 10), "jobKind": args.Kind()},
	}); err != nil {
		return httpapi.Reply{}, err
	}
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusAccepted, gen.TVPackRetryAccepted{ReservationId: id, Version: row.Version + 1})
}

// An observation retry can outlive the authorization and placement that
// allowed it to be queued. Recheck them without entering the add path.
func (work tvPackAttempt) checkRecoveryObservation(ctx context.Context, row *ent.Download) error {
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		current, err := store.ReadTVPack(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version || !current.AddIntent || !matchesPackReservation(current) {
			return store.ErrStaleClaim
		}
		pack := current.Edges.TvPack
		slot, err := tx.Catalog.TitleSlot.Get(ctx, pack.TitleSlotID)
		if err != nil {
			return err
		}
		if slot.RootFolderID != pack.RootFolderID || slot.Path != pack.PlacementPath {
			return river.JobCancel(errTVPackStale)
		}
		target, err := tvPackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
		if err != nil {
			return err
		}
		_, err = currentTVPackPrincipal(ctx, tx.Catalog, pack.RequesterID, target)
		return err
	})
}
