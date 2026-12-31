package tv

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"io/fs"
	"time"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"entgo.io/ent/dialect/sql"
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
	case errors.Is(err, tvimportplan.ErrUnsafePayload), errors.Is(err, placement.ErrSourceChanged):
		return importpipeline.SourceNotAccessible, true
	case errors.Is(err, tvimportplan.ErrDestination), errors.Is(err, tvcatalog.ErrTVImportPathTaken), errors.Is(err, placement.ErrConflict):
		return importpipeline.DestinationOccupied, true
	case errors.Is(err, ErrImportName):
		return importpipeline.DestinationInvalid, true
	case errors.Is(err, ErrImportRoot), errors.Is(err, placement.ErrRootMarkerMismatch), errors.Is(err, placement.ErrRootMarkerMissing):
		return importpipeline.RootFolderMissing, true
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return importpipeline.MinimumFreeSpace, true
	case errors.Is(err, fs.ErrNotExist):
		return importpipeline.SourceMissing, true
	case errors.Is(err, tvcatalog.ErrTVImportSlotCovered):
		return importpipeline.AlreadyImported, true
	default:
		return "", false
	}
}

// refuseOr applies the shared reason policy to the pending targets.
func (work PackImportAttempt) refuseOr(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, store.ErrStaleClaim) || ctx.Err() != nil {
		return err
	}
	var check packCheckRefusal
	var detail string
	if errors.As(err, &check) {
		detail = string(check)
	} else {
		code, ok := packRefusalCode(err)
		if !ok {
			// An authority or ownership change can invalidate a plan after
			// publication. Compensate its file effects while keeping the
			// reservation available for the existing recovery flow.
			if errors.Is(err, ErrPackStale) || errors.Is(err, ErrPackUnavailable) {
				row, readErr := downloadrow.ReadTVPack(ctx, work.app.store.Catalog, work.Job.Args.GrabID)
				if readErr != nil {
					return errors.Join(err, readErr)
				}
				journal, readErr := ReadPackJournal(ctx, work.app.store.Catalog, row.ID)
				if readErr != nil {
					return errors.Join(err, readErr)
				}
				if len(journal) != 0 {
					return errors.Join(err, work.undoPendingPack(ctx, row, journal))
				}
			}
			return err
		}
		detail = string(code)
	}
	return work.refuse(ctx, detail)
}

func (work PackImportAttempt) refuse(ctx context.Context, detail string) error {
	app := work.app
	row, err := downloadrow.ReadTVPack(ctx, app.store.Catalog, work.Job.Args.GrabID)
	if err != nil {
		return err
	}
	l, err := importing.DecideRefusal(ctx, app.store.Catalog, row, detail)
	if err != nil {
		return err
	}
	if l.Next == importpipeline.NextRetry || detail == importing.ProbeToolMissingDetail {
		retry, err := work.readPackRetry(ctx)
		if err != nil {
			return err
		}
		now := app.ports.Clock().UTC()
		if retry.Started.IsZero() {
			retry.Started = now
		}
		if delay, ok := importpipeline.TransientDelay(now.Sub(retry.Started)); ok {
			retry.Next = now.Add(delay)
			retry.Attempts++
			return work.snoozeRefusal(ctx, detail, retry, delay)
		}
		l.Next = importpipeline.NextBlocked
		detail = string(importpipeline.TransientExhausted)
	}
	journal, err := ReadPackJournal(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) > 0 && detail != string(importpipeline.TransientExhausted) {
		if err := work.undoPendingPack(ctx, row, journal); err != nil {
			return err
		}
	}
	return store.Complete(ctx, app.store, work.Fence, work.Job, func(tx *store.Tx) error {
		if err := work.checkPackEffectFence(ctx, tx); err != nil {
			return err
		}
		recorded, err := settleRecordedPackTargets(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		switch l.Next {
		case importpipeline.NextFail:
			return work.changePack(ctx, tx, download.PhaseFailed, detail, func(tx *store.Tx, updated *ent.Download) error {
				if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
					return err
				}
				if err := app.ports.FailDownload(ctx, tx, updated, downloads.FailureClient{Torrent: updated.TorrentTarget != ""}, detail,
					policy.ActionParams{Blocklist: true}); err != nil {
					return err
				}
				if updated.TorrentTarget == "" {
					if err := app.ports.PlanFailedUsenetCleanup(ctx, tx, updated.ID, detail); err != nil {
						return err
					}
				}
				// This is a settled payload with unverified placements. The
				// remove-failed setting can still remove its history entry.
				if err := tx.Catalog.Download.UpdateOneID(updated.ID).
					Where(download.RemovalEQ(download.RemovalRemoveData)).SetRemoval(download.RemovalRemove).Exec(ctx); err != nil && !ent.IsNotFound(err) {
					return err
				}
				if err := app.search.ResolveDownloadHolds(ctx, tx, updated.ID); err != nil {
					return err
				}
				return app.search.requestPackRedownloads(ctx, tx, updated, string(l.Code))
			})
		case importpipeline.NextImported:
			if recorded {
				// Keep the NZBFast history and payload for operator cleanup.
				// There is no verified destination for every pack file.
				return work.changePack(ctx, tx, download.PhaseImported, "partial_library_files_recorded", func(tx *store.Tx, updated *ent.Download) error {
					if err := importing.SettleTargets(ctx, tx, updated.ID, l); err != nil {
						return err
					}
					if updated.TorrentTarget != "" {
						if err := app.startPackSeeding(ctx, tx, updated); err != nil {
							return err
						}
					}
					return app.search.ResolveDownloadHolds(ctx, tx, updated.ID)
				})
			}
			updated, err := importing.FinishImportNotWanted(ctx, tx, row.ID, work.Version)
			if err != nil {
				return err
			}
			if err := importing.SettleTargets(ctx, tx, row.ID, l); err != nil {
				return err
			}
			if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
				return err
			}
			if updated.TorrentTarget != "" {
				if err := app.startPackSeeding(ctx, tx, updated); err != nil {
					return err
				}
			}
			if err := notifyPack(ctx, tx, row.ID, contract.DownloadImported, ""); err != nil {
				return err
			}
			return app.search.ResolveDownloadHolds(ctx, tx, row.ID)
		default:
			return work.changePack(ctx, tx, download.PhaseImportBlocked, detail, nil)
		}
	})
}

// settleRecordedPackTargets promotes only files already committed by
// Record, including legacy rows whose target claims are still pending.
func settleRecordedPackTargets(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	journal, err := ReadPackJournal(ctx, tx.Catalog, id)
	if err != nil {
		return false, err
	}
	recorded := false
	for _, op := range journal {
		if op.FileID == nil {
			continue
		}
		recorded = true
		for _, slot := range op.ItemSlotIds {
			if err := downloadrow.ImportDownloadTarget(ctx, tx.Catalog, id, slot, *op.FileID); err != nil {
				return false, err
			}
		}
	}
	return recorded, nil
}

const packRetryEvent = "pack_import_retry"

type packRetryClock struct {
	Started  time.Time
	Next     time.Time
	Attempts int
}

func (work PackImportAttempt) readPackRetry(ctx context.Context) (packRetryClock, error) {
	return readPackRetryClock(ctx, work.app.store.Catalog, work.Job.Args.GrabID)
}

func readPackRetryClock(ctx context.Context, catalog *ent.Client, id string) (packRetryClock, error) {
	event, err := catalog.DownloadEvent.Query().
		Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ(packRetryEvent)).
		Order(downloadevent.ByID(sql.OrderDesc())).First(ctx)
	var retry packRetryClock
	if ent.IsNotFound(err) {
		return retry, nil
	}
	if err != nil {
		return retry, err
	}
	err = json.Unmarshal(event.Data, &retry)
	return retry, err
}

func (work PackImportAttempt) packRetryWait(ctx context.Context) error {
	retry, err := work.readPackRetry(ctx)
	if err != nil {
		return err
	}
	if delay := retry.Next.Sub(work.app.ports.Clock()); delay > 0 {
		return river.JobSnooze(delay)
	}
	return nil
}

func (work PackImportAttempt) snoozeRefusal(ctx context.Context, detail string, retry packRetryClock, delay time.Duration) error {
	data, err := json.Marshal(retry)
	if err != nil {
		return err
	}
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.checkPackEffectFence(ctx, tx); err != nil {
			return err
		}
		if _, err := settleRecordedPackTargets(ctx, tx, work.Job.Args.GrabID); err != nil {
			return err
		}
		return work.changePack(ctx, tx, download.PhaseImporting, detail, func(tx *store.Tx, updated *ent.Download) error {
			return tx.Catalog.DownloadEvent.Create().SetDownloadID(updated.ID).SetType(packRetryEvent).SetReason(detail).SetData(data).Exec(ctx)
		})
	})
	if err != nil {
		return err
	}
	return river.JobSnooze(delay)
}

func (work PackImportAttempt) undoPendingPack(ctx context.Context, row *ent.Download, journal []*ent.TVPackPlacement) error {
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	root, err := work.app.store.Catalog.RootFolder.Get(ctx, row.Edges.TvPack.RootFolderID)
	if err != nil {
		return err
	}
	for _, op := range journal {
		if op.FileID == nil {
			if err := importing.UndoPackImportOp(ctx, work.app.store, work.checkPackEffectFence, row.ID, packFilePlan(root, op)); err != nil {
				return err
			}
		}
	}
	return nil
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
	if then != nil {
		if err := then(tx, updated); err != nil {
			return err
		}
	}
	switch phase {
	case download.PhaseImported:
		return notifyPack(ctx, tx, updated.ID, contract.DownloadImported, "")
	case download.PhaseFailed, download.PhaseImportBlocked:
		return NotifyObservation(ctx, tx, updated, "")
	}
	return nil
}
