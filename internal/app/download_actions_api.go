package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvkind "github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

const downloadActionPermission = "activity:delete"

func isDownloadAction(operation string) bool {
	return operation == "failDownload" || operation == "removeDownload" || operation == "ignoreDownload"
}

// authorizeDownloadAction requires activity:delete on every library target of
// the Download: a movie's library, or each episode's current root and the root
// of a journaled import.
func authorizeDownloadAction(ctx context.Context, catalog *ent.Client, id string) error {
	row, err := catalog.Download.Query().Where(download.IDEQ(id)).
		WithTargets(tvkind.WithTargetSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot().WithItem() })).Only(ctx)
	if err != nil {
		return notFound(err, "Download not found.")
	}
	for _, target := range row.Edges.Targets {
		slot := target.Edges.ItemSlot
		if slot.Edges.Item.Kind != item.KindEpisode {
			movie, err := catalogrow.MovieByID(ctx, catalog, target.ItemID)
			if err != nil {
				return notFound(err, "Download not found.")
			}
			if err := authorizeMovie(ctx, catalog, downloadActionPermission, movie); err != nil {
				return err
			}
			continue
		}
		if err := tvkind.AuthorizeAcquisitionSlot(ctx, catalog, downloadActionPermission, slot, authorizeTarget); err != nil {
			return err
		}
		if row.RootFolderID == nil || *row.RootFolderID == slot.Edges.TitleSlot.RootFolderID {
			continue
		}
		groups, err := identity.RootLibraryGroups(ctx, catalog, []string{*row.RootFolderID})
		if err != nil {
			return err
		}
		if err := authorizeTarget(ctx, downloadActionPermission, access.Target{Kind: access.KindTV, LibraryGroups: groups}); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) importRunning(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(1).
		States("running").Where(`args ->> 'action' IN ('import', 'tv_import') AND args ->> 'target' = @target`,
		river.NamedArgs{"target": id}))
	if err != nil {
		return false, err
	}
	if len(jobs.Jobs) > 0 {
		return true, nil
	}
	// A season pack places its files in its own import job (D30).
	jobs, err = app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(tv.PackImportArgs{}.Kind()).First(1).
		States("running").Where(`args ->> 'grabId' = @target`, river.NamedArgs{"target": id}))
	if err != nil {
		return false, err
	}
	return len(jobs.Jobs) > 0, nil
}

func (app *App) downloadAction(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, call httpapi.Call) (httpapi.Reply, error) {
	result, err := downloads.ApplyUserAction(ctx, tx, downloads.ActionInput{
		ID: call.DownloadID, Version: call.Version, Actor: requestPrincipal(ctx).UserID, Operation: call.Operation,
		Blocklist: call.Blocklist, Search: call.Search, DeleteData: call.DeleteData,
	}, downloads.ActionHooks{
		ImportRunning: app.importRunning,
		Fail: func(ctx context.Context, tx *store.Tx, row *ent.Download, torrent, untouched bool, options policy.ActionParams) error {
			return app.downloadFailures().FailDownload(ctx, tx, row, downloads.FailureClient{Torrent: torrent, Blackhole: untouched}, downloads.DetailUserFailed, options)
		},
		PlanUsenet:       app.planUsenetCleanup,
		PlanFailedUsenet: app.planFailedUsenetCleanup,
		EnqueueCleanup:   app.enqueueCleanup,
		EnqueueSeed: func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return app.enqueueSeed(ctx, tx, row, 0)
		},
		// R8 supplies the TV and movie notifications, hold handling and fallback.
		AfterDisposition: func(ctx context.Context, tx *store.Tx, row *ent.Download, tv bool, phase download.Phase, actor, detail string) error {
			if tv {
				if err := tvkind.PublishDownload(ctx, tx, row, "updated"); err != nil {
					return err
				}
				if phase == download.PhaseFailed {
					if err := tvkind.NotifyObservation(ctx, tx, row, actor); err != nil {
						return err
					}
				}
				return app.tvSearch().ResolveDownloadHolds(ctx, tx, row.ID)
			}
			if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version); err != nil {
				return err
			}
			if phase == download.PhaseFailed {
				if err := downloads.PublishDownload(ctx, tx, contract.DownloadFailed, row, actor, detail, Slot, nil, ""); err != nil {
					return err
				}
			}
			movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
			if err != nil {
				return err
			}
			return app.movieSearch().PromoteFallback(ctx, tx, movieID, app.clock())
		},
	})
	switch {
	case errors.Is(err, downloads.ErrActionFinished):
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This download has already finished.")
	case errors.Is(err, downloads.ErrActionStale):
		return httpapi.Reply{}, problem(http.StatusPreconditionFailed, "precondition_failed", "The download changed since this version.")
	case errors.Is(err, downloads.ErrActionImporting):
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This download is being imported. Try again when the import job ends.")
	case errors.Is(err, downloads.ErrActionMissing):
		return httpapi.Reply{}, problem(http.StatusNotFound, "not_found", "Download not found.")
	case err != nil:
		return httpapi.Reply{}, err
	}
	row := result.Download
	if err := audit.Record(identity.AuditRecord{Action: "download." + result.Event, Outcome: auditevent.OutcomeOk, TargetType: "download", TargetID: row.ID,
		Diff: result.Data}); err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, gen.DownloadActionResult{Id: uuid.MustParse(row.ID), Phase: gen.DownloadActionResultPhase(row.Phase),
		Detail: row.Detail, Version: row.Version})
}
