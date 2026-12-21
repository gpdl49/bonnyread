package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvdownload"
)

const tvImportPermission = "library:execute:import"

// authorizeTVImportRetry requires the import permission on the episode's
// current root and, if the series has moved since, also on the journaled root
// that the import writes to.
func authorizeTVImportRetry(ctx context.Context, catalog *ent.Client, id string) error {
	row, err := catalog.TVDownload.Query().Where(tvdownload.IDEQ(id)).WithItemSlot(func(slot *ent.ItemSlotQuery) {
		slot.WithTitleSlot()
	}).Only(ctx)
	if err != nil {
		return notFound(err, "TV download not found.")
	}
	if err := authorizeTVAcquisitionSlot(ctx, catalog, tvImportPermission, row.Edges.ItemSlot); err != nil {
		return err
	}
	if row.RootFolderID == nil || *row.RootFolderID == row.Edges.ItemSlot.Edges.TitleSlot.RootFolderID {
		return nil
	}
	groups, err := rootLibraryGroups(ctx, catalog, []string{*row.RootFolderID})
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, tvImportPermission, httpapi.Target{Kind: httpapi.KindTV, LibraryGroups: groups})
}

// retryTVImport queues the journaled import again. The caller has authorized
// it. The import worker repeats every root, path, space and content check, so
// a conflict that remains blocks the download again.
func (app *App) retryTVImport(ctx context.Context, tx *store.Tx, id string, version int64) (httpapi.Reply, error) {
	row, err := tx.RetryTVImport(ctx, id, version)
	if err != nil {
		return httpapi.Reply{}, tvImportRetryProblem(err)
	}
	// enqueue dedupes per owner, so it cannot replace this check.
	_, live, err := app.tvImportJobs(ctx, tx, id)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if live {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "An import job is still active for this TV download.")
	}
	if err := publishTVDownload(ctx, tx, row, "updated"); err != nil {
		return httpapi.Reply{}, err
	}
	job, err := app.enqueue(ctx, tx, workArgs{Action: tvImportAction, Target: id, Owner: app.server.OwnerName,
		Requester: requestPrincipal(ctx).UserID}, 0)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return acceptedJob(job)
}

func tvImportRetryProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrTVDownloadStale):
		return problem(http.StatusPreconditionFailed, "precondition_failed", "The TV download changed since this version.")
	case errors.Is(err, store.ErrTVDownloadRestored):
		return problem(http.StatusConflict, "conflict", "This TV download was restored from a sanitized backup and cannot resume.")
	case errors.Is(err, store.ErrTVTransitionForbidden), errors.Is(err, store.ErrTVJournalRequired):
		return problem(http.StatusConflict, "conflict", "This TV download has no planned import to retry.")
	case errors.Is(err, store.ErrTVImportTargetInvalid):
		return problem(http.StatusConflict, "conflict", "The TV episode is no longer in the catalog.")
	case errors.Is(err, store.ErrTVImportSlotCovered):
		return problem(http.StatusConflict, "conflict", "The TV episode already has a file.")
	default:
		return err
	}
}
