package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Scope is checked before looking up idempotency records, including on replay.
func (app *App) authorizeTVPackRetry(ctx context.Context, tx *store.Tx, id string) (*ent.Download, error) {
	row, err := store.ReadTVPack(ctx, tx.Catalog, id)
	if err != nil {
		return nil, notFound(err, "TV pack reservation not found.")
	}
	pack := row.Edges.TvPack
	target, err := tvPackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
	if err != nil {
		return nil, err
	}
	operator, err := app.tvSearch().ReloadPackPrincipal(ctx, tx.Catalog, requestPrincipal(ctx).UserID)
	if errors.Is(err, tv.ErrPackUnavailable) {
		return nil, &access.ScopeDenied{Permission: tv.ImportPermission, Detail: "TV pack recovery requires an active operator."}
	}
	if err != nil {
		return nil, err
	}
	check := func(target access.Target) error {
		if err := authorizeTarget(ctx, tv.ImportPermission, target); err != nil {
			return err
		}
		return authorizeTarget(operator, tv.ImportPermission, target)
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
	if _, err := app.tvSearch().PackAuthority(ctx, tx.Catalog, pack, target); err != nil {
		var denied *access.ScopeDenied
		var p *tv.Problem
		if errors.Is(err, tv.ErrPackUnavailable) || errors.As(err, &denied) || errors.As(err, &p) && p.Status == http.StatusNotFound {
			return nil, problem(http.StatusConflict, "conflict", "The original requester no longer has access to this TV pack.")
		}
		return nil, err
	}
	return row, nil
}

func tvPackRootTarget(ctx context.Context, catalog *ent.Client, root string) (access.Target, error) {
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{root})
	return access.Target{Kind: access.KindTV, LibraryGroups: groups}, err
}

func packPlacementChanged() error {
	return problem(http.StatusConflict, "conflict", "The TV pack's original placement changed.")
}

func (app *App) retryTVPackReservation(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, row *ent.Download, version int64) (httpapi.Reply, error) {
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
	if err := audit.Record(identity.AuditRecord{
		Action: "tv_pack.retry", Outcome: auditevent.OutcomeOk, TargetType: "tv_pack_reservation", TargetID: row.ID,
		Diff: map[string]any{"rootId": row.Edges.TvPack.RootFolderID, "version": row.Version + 1,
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
			return river.JobCancel(tv.ErrPackStale)
		}
		target, err := tvPackRootTarget(ctx, tx.Catalog, pack.RootFolderID)
		if err != nil {
			return err
		}
		_, err = work.app.tvSearch().PackAuthority(ctx, tx.Catalog, pack, target)
		return err
	})
}
