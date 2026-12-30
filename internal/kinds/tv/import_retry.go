package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/riverqueue/river/rivertype"

	"context"
	"errors"
	"net/http"
	"strconv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

const ImportPermission = "library:execute:import"

// authorizeTVImportRetry requires the import permission on the episode's
// current root and, if the series has moved since, also on the journaled root
// that the import writes to.
func (s *Search) AuthorizeImportRetry(ctx context.Context, catalog *ent.Client, id string) error {
	row, err := catalog.Download.Query().Where(download.IDEQ(id), downloadrow.TargetsItemKind(item.KindEpisode)).
		WithTargets(WithTargetSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot() })).Only(ctx)
	if err != nil {
		return notFound(err, "TV download not found.")
	}
	slot := TargetSlot(row)
	if err := AuthorizeAcquisitionSlot(ctx, catalog, ImportPermission, slot, s.authorize); err != nil {
		return err
	}
	if row.RootFolderID == nil || *row.RootFolderID == slot.Edges.TitleSlot.RootFolderID {
		return nil
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{*row.RootFolderID})
	if err != nil {
		return err
	}
	return s.authorize(ctx, ImportPermission, access.Target{Kind: access.KindTV, LibraryGroups: groups})
}

// retryTVImport queues the journaled import again and audits it in the same
// Tx. The caller has authorized it, so the audit always has an actor. The
// import worker repeats every root, path, space and content check, so a
// conflict that remains blocks the download again.
func (s *Search) RetryImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64, requester string) (*rivertype.JobRow, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	action := workflow.TVImportAction
	if row.Phase == download.PhaseImported && row.Detail == importing.CleanupConflictDetail {
		if err := store.CheckTVDownloadResumable(row); err != nil {
			return nil, tvImportRetryProblem(err)
		}
		if row.Version != version {
			return nil, tvImportRetryProblem(store.ErrTVDownloadStale)
		}
		pending, err := tx.Catalog.ImportOp.Query().Where(importop.OwnerEQ(id),
			importop.StateIn(importop.StateRecorded, importop.StateCleaned)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !pending || row.RootFolderID == nil {
			return nil, tvImportRetryProblem(store.ErrTVTransitionForbidden)
		}
		action = importing.RetireCleanAction
		row, err = downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, row.Phase, row.Phase, nil)
		if errors.Is(err, downloadrow.ErrDownloadMoved) {
			return nil, tvImportRetryProblem(store.ErrTVDownloadStale)
		}
	} else {
		row, err = tvcatalog.RetryTVImport(ctx, tx, id, version)
	}
	if err != nil {
		return nil, tvImportRetryProblem(err)
	}
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return nil, err
	}
	// The import and cleanup lanes dedupe per owner. Check the latest
	// job for this download before allowing a different operator to retry.
	newest, live, err := importJobsForAction(ctx, s.db, tx, id, action)
	if err != nil {
		return nil, err
	}
	if live && (action == workflow.TVImportAction || newest.State == rivertype.JobStateRunning) {
		return nil, problem(http.StatusConflict, "conflict", "An import job is still active for this TV download.")
	}
	if err := PublishDownload(ctx, tx, row, "updated"); err != nil {
		return nil, err
	}
	var job *rivertype.JobRow
	if live {
		job, err = s.db.Queue.JobRetryTx(ctx, tx.SQL, newest.ID)
	} else {
		job, err = s.enqueue(ctx, tx, workflow.Args{Action: action, Target: id, Owner: s.owner(), Requester: requester}, 0)
	}
	if err != nil {
		return nil, err
	}
	// Identifiers only: the row also holds the NZB URL and journaled paths.
	if err := audit.Record(identity.AuditRecord{
		Action: "tv_download.import_retried", Outcome: auditevent.OutcomeOk, TargetType: "tv_download", TargetID: row.ID,
		Diff: map[string]any{"itemSlotId": strconv.FormatInt(slotID, 10), "rootId": *row.RootFolderID, "version": row.Version,
			"jobId": strconv.FormatInt(job.ID, 10)},
	}); err != nil {
		return nil, err
	}
	return job, nil
}

func tvImportRetryProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrTVDownloadStale):
		return problem(http.StatusPreconditionFailed, "precondition_failed", "The TV download changed since this version.")
	case errors.Is(err, store.ErrTVDownloadRestored):
		return problem(http.StatusConflict, "conflict", "This TV download was restored from a sanitized backup and cannot resume.")
	case errors.Is(err, store.ErrTVTransitionForbidden), errors.Is(err, store.ErrTVJournalRequired):
		return problem(http.StatusConflict, "conflict", "This TV download has no planned import to retry.")
	case errors.Is(err, tvcatalog.ErrTVImportTargetInvalid):
		return problem(http.StatusConflict, "conflict", "The TV episode is no longer in the catalog.")
	case errors.Is(err, tvcatalog.ErrTVImportSlotCovered):
		return problem(http.StatusConflict, "conflict", "The TV episode already has a file.")
	default:
		return err
	}
}
