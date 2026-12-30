package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/tvimportplan"
)

// packRefusalCode maps a season pack import error to the import pipeline
// code it stands for (IMP-030, DLD-084). An error without a code (a stale
// reservation, an unreachable client, an I/O failure) keeps River's retry
// and the reservation's recovery path.
func packRefusalCode(err error) (importpipeline.Code, bool) {
	switch {
	case errors.Is(err, tvimportplan.ErrGrabMismatch):
		return importpipeline.GrabMismatch, true
	case errors.Is(err, tvimportplan.ErrFolderMismatch):
		return importpipeline.FolderMismatch, true
	case errors.Is(err, tvimportplan.ErrDuplicateEpisode), errors.Is(err, tvimportplan.ErrMixedGain):
		// Two videos claim an episode, or one video spans episodes the pack
		// gains and episodes it does not: which file to place needs a user.
		return importpipeline.AmbiguousMatch, true
	case errors.Is(err, tvimportplan.ErrMissingEpisode):
		return importpipeline.PartialSeason, true
	case errors.Is(err, tvimportplan.ErrExistingCoverage):
		return importpipeline.ExistingFileCoversMoreItems, true
	case errors.Is(err, tvimportplan.ErrUnsafePayload):
		return importpipeline.SourceNotAccessible, true
	case errors.Is(err, tvimportplan.ErrDestination), errors.Is(err, store.ErrTVImportPathTaken), errors.Is(err, placement.ErrConflict):
		return importpipeline.DestinationOccupied, true
	case errors.Is(err, tv.ErrImportName):
		return importpipeline.DestinationInvalid, true
	case errors.Is(err, tv.ErrImportRoot), errors.Is(err, placement.ErrRootMarkerMismatch), errors.Is(err, placement.ErrRootMarkerMissing):
		return importpipeline.RootFolderMissing, true
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return importpipeline.MinimumFreeSpace, true
	case errors.Is(err, store.ErrTVImportSlotCovered):
		return importpipeline.AlreadyImported, true
	default:
		return "", false
	}
}

// refuseOr applies the reason policy to a pack import error that stands for
// an import code (DLD-086) and returns any other error unchanged. Once a
// placement is recorded the pack has library files, so later errors keep
// the retry: refusing then would reject targets whose files exist.
func (work tvPackImportAttempt) refuseOr(ctx context.Context, err error) error {
	code, ok := packRefusalCode(err)
	if !ok {
		return err
	}
	journal, readErr := readPackJournal(ctx, work.app.store.Catalog, work.job.Args.GrabID)
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	for _, op := range journal {
		if op.FileID != nil {
			return err
		}
	}
	return work.refuse(ctx, code)
}

// refuse records a pack import refusal under the reason policy, like the
// episode importer (DLD-086): retry snoozes the job with the transient
// backoff, fail fails the pack and rejects its targets, not_wanted finishes
// it imported(not_an_upgrade), and anything else blocks it until the user
// acts (the reservation retry resumes it).
func (work tvPackImportAttempt) refuse(ctx context.Context, code importpipeline.Code) error {
	app := work.app
	row, err := store.ReadTVPack(ctx, app.store.Catalog, work.job.Args.GrabID)
	if err != nil {
		return err
	}
	l, err := importing.DecideRefusal(ctx, app.store.Catalog, row, string(code))
	if err != nil {
		return err
	}
	if l.Next == importpipeline.NextRetry {
		if delay, ok := importRetryDelay(time.Since(work.job.CreatedAt)); ok {
			err := app.store.Transact(ctx, func(tx *store.Tx) error {
				if err := app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
					return err
				}
				return work.changePack(ctx, tx, download.PhaseImporting, string(code), nil)
			})
			if err != nil {
				return err
			}
			return river.JobSnooze(delay)
		}
		l.Next = importpipeline.NextBlocked
	}
	return store.Complete(ctx, app.store, work.fence, work.job, func(tx *store.Tx) error {
		switch l.Next {
		case importpipeline.NextFail:
			return work.changePack(ctx, tx, download.PhaseFailed, string(code), func(tx *store.Tx, updated *ent.Download) error {
				if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
					return err
				}
				if err := app.planFailedUsenetCleanup(ctx, tx, updated.ID, updated.Detail); err != nil {
					return err
				}
				// Blocklist the release and re-evaluate the season's holds
				// (EVL-058, EVL-079), like a failed episode grab.
				return app.tvSearch().GrabEnded(ctx, tx, updated)
			})
		case importpipeline.NextImported:
			current, err := store.ReadTVPack(ctx, tx.Catalog, row.ID)
			if err != nil {
				return err
			}
			if current.Version != work.version || current.Phase != download.PhaseImporting {
				return store.ErrStaleClaim
			}
			updated, err := importing.FinishImportNotWanted(ctx, tx, current.ID, current.Version)
			if err != nil {
				return err
			}
			if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
				return err
			}
			if err := tv.PublishDownload(ctx, tx, updated, "updated"); err != nil {
				return err
			}
			return app.tvSearch().ResolveDownloadHolds(ctx, tx, updated.ID)
		default:
			return work.changePack(ctx, tx, download.PhaseImportBlocked, string(code), nil)
		}
	})
}

// changePack moves the importing pack to phase with detail through the
// Download's compare-and-swap at the attempt's version, publishes it and
// runs then in the same transaction.
func (work tvPackImportAttempt) changePack(ctx context.Context, tx *store.Tx, phase download.Phase, detail string,
	then func(*store.Tx, *ent.Download) error) error {
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, work.job.Args.GrabID, work.version, download.PhaseImporting, phase,
		func(update *ent.DownloadUpdateOne) { update.SetDetail(detail) })
	if err != nil {
		return err
	}
	if err := tv.PublishDownload(ctx, tx, updated, "updated"); err != nil {
		return err
	}
	if then == nil {
		return nil
	}
	return then(tx, updated)
}
