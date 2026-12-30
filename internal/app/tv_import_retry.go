package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

const tvImportPermission = "library:execute:import"

// authorizeTVImportRetry requires the import permission on the episode's
// current root and, if the series has moved since, also on the journaled root
// that the import writes to.
func authorizeTVImportRetry(ctx context.Context, catalog *ent.Client, id string) error {
	row, err := catalog.Download.Query().Where(download.IDEQ(id), downloadrow.TargetsItemKind(item.KindEpisode)).
		WithTargets(withTVTargetSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot() })).Only(ctx)
	if err != nil {
		return notFound(err, "TV download not found.")
	}
	slot := tvTargetSlot(row)
	if err := tv.AuthorizeAcquisitionSlot(ctx, catalog, tvImportPermission, slot, authorizeTarget); err != nil {
		return err
	}
	if row.RootFolderID == nil || *row.RootFolderID == slot.Edges.TitleSlot.RootFolderID {
		return nil
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{*row.RootFolderID})
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, tvImportPermission, access.Target{Kind: access.KindTV, LibraryGroups: groups})
}

// retryTVImport queues the journaled import again and audits it in the same
// Tx. The caller has authorized it, so the audit always has an actor. The
// import worker repeats every root, path, space and content check, so a
// conflict that remains blocks the download again.
func (app *App) retryTVImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64) (httpapi.Reply, error) {
	row, err := tx.RetryTVImport(ctx, id, version)
	if err != nil {
		return httpapi.Reply{}, tvImportRetryProblem(err)
	}
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return httpapi.Reply{}, err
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
	// Identifiers only: the row also holds the NZB URL and journaled paths.
	if err := audit.Record(identity.AuditRecord{
		Action: "tv_download.import_retried", Outcome: auditevent.OutcomeOk, TargetType: "tv_download", TargetID: row.ID,
		Diff: map[string]any{"itemSlotId": strconv.FormatInt(slotID, 10), "rootId": *row.RootFolderID, "version": row.Version,
			"jobId": strconv.FormatInt(job.ID, 10)},
	}); err != nil {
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
