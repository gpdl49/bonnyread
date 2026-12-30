package tv

import (
	"context"
	"errors"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"time"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/importplan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

type packCheckRefusal string

func (r packCheckRefusal) Error() string { return string(r) }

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
	case errors.Is(err, tvimportplan.ErrDestination), errors.Is(err, tvcatalog.ErrTVImportPathTaken), errors.Is(err, placement.ErrConflict):
		return importpipeline.DestinationOccupied, true
	case errors.Is(err, ErrImportName):
		return importpipeline.DestinationInvalid, true
	case errors.Is(err, ErrImportRoot), errors.Is(err, placement.ErrRootMarkerMismatch), errors.Is(err, placement.ErrRootMarkerMissing):
		return importpipeline.RootFolderMissing, true
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return importpipeline.MinimumFreeSpace, true
	case errors.Is(err, tvcatalog.ErrTVImportSlotCovered):
		return importpipeline.AlreadyImported, true
	default:
		return "", false
	}
}

// refuseOr applies the reason policy to a pack import error that stands for
// an import code (DLD-086) and returns any other error unchanged. Once a
// placement is recorded the pack has library files, so later errors keep
// the retry: refusing then would reject targets whose files exist.
func (work PackImportAttempt) refuseOr(ctx context.Context, err error) error {
	var check packCheckRefusal
	checked := errors.As(err, &check)
	detail := string(check)
	if !checked {
		code, ok := packRefusalCode(err)
		if !ok {
			return err
		}
		detail = string(code)
	}
	journal, readErr := ReadPackJournal(ctx, work.app.store.Catalog, work.Job.Args.GrabID)
	if readErr != nil {
		return errors.Join(err, readErr)
	}
	for _, op := range journal {
		if op.FileID != nil {
			return err
		}
	}
	return work.refuse(ctx, detail, checked)
}

// refuse records a pack import refusal under the reason policy, like the
// episode importer (DLD-086): retry snoozes the job with the transient
// backoff, fail fails the pack and rejects its targets, not_wanted finishes
// it imported(not_an_upgrade), and anything else blocks it until the user
// acts (the reservation retry resumes it).
func (work PackImportAttempt) refuse(ctx context.Context, detail string, checked bool) error {
	app := work.app
	row, err := downloadrow.ReadTVPack(ctx, app.store.Catalog, work.Job.Args.GrabID)
	if err != nil {
		return err
	}
	delay, canSnooze := importpipeline.TransientDelay(time.Since(work.Job.CreatedAt))
	if detail == importing.ProbeToolMissingDetail && canSnooze {
		return work.snoozeRefusal(ctx, detail, delay)
	}
	l, err := importing.DecideRefusal(ctx, app.store.Catalog, row, detail)
	if err != nil {
		return err
	}
	if l.Next == importpipeline.NextRetry {
		if !checked && canSnooze {
			return work.snoozeRefusal(ctx, detail, delay)
		}
		l.Next = importpipeline.NextBlocked
	}
	return store.Complete(ctx, app.store, work.Fence, work.Job, func(tx *store.Tx) error {
		switch l.Next {
		case importpipeline.NextFail:
			return work.changePack(ctx, tx, download.PhaseFailed, detail, func(tx *store.Tx, updated *ent.Download) error {
				if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
					return err
				}
				if err := app.ports.PlanFailedUsenetCleanup(ctx, tx, updated.ID, updated.Detail); err != nil {
					return err
				}
				// Blocklist the release and re-evaluate the season's holds
				// (EVL-058, EVL-079), like a failed episode grab.
				if err := app.search.GrabEnded(ctx, tx, updated); err != nil {
					return err
				}
				if checked {
					return app.search.Redownload(ctx, tx, updated, valueOf(row.Edges.TvPack.RequesterID))
				}
				return nil
			})
		case importpipeline.NextImported:
			current, err := downloadrow.ReadTVPack(ctx, tx.Catalog, row.ID)
			if err != nil {
				return err
			}
			if current.Version != work.Version || current.Phase != download.PhaseImporting {
				return store.ErrStaleClaim
			}
			updated, err := importing.FinishImportNotWanted(ctx, tx, current.ID, current.Version)
			if err != nil {
				return err
			}
			if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
				return err
			}
			if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
				return err
			}
			return app.search.ResolveDownloadHolds(ctx, tx, updated.ID)
		default:
			return work.changePack(ctx, tx, download.PhaseImportBlocked, detail, nil)
		}
	})
}

func (work PackImportAttempt) snoozeRefusal(ctx context.Context, detail string, delay time.Duration) error {
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
			return err
		}
		return work.changePack(ctx, tx, download.PhaseImporting, detail, nil)
	})
	if err != nil {
		return err
	}
	return river.JobSnooze(delay)
}

// changePack moves the importing pack to phase with detail through the
// Download's compare-and-swap at the attempt's version, publishes it and
// runs then in the same transaction.
func (work PackImportAttempt) changePack(ctx context.Context, tx *store.Tx, phase download.Phase, detail string,
	then func(*store.Tx, *ent.Download) error) error {
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, work.Job.Args.GrabID, work.Version, download.PhaseImporting, phase,
		func(update *ent.DownloadUpdateOne) { update.SetDetail(detail) })
	if err != nil {
		return err
	}
	if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
		return err
	}
	if then == nil {
		return nil
	}
	return then(tx, updated)
}
