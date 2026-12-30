package movie

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// importRetry keeps a movie import that a transient refusal stopped in
// importing with the DLD-085 backoff, and blocks it once the budget is spent.
func (work *DownloadAttempt) importRetry(ctx context.Context, row *ent.Download, detail string) error {
	delay, ok := ImportRetryDelay(time.Since(work.Job.CreatedAt))
	if !ok {
		return work.RecordAndFollow(ctx, row, nzbfast.Observation{Phase: "import_blocked", Detail: detail}, nil, "", 0)
	}
	if row.Detail != detail {
		err := work.db.Transact(ctx, func(tx *store.Tx) error {
			if err := work.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
				return err
			}
			if _, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
				update.SetDetail(detail)
			}); err != nil {
				return err
			}
			return store.PublishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1)
		})
		if err != nil {
			return err
		}
	}
	// Snooze the same job. Enqueuing an import while it runs hits its
	// per-movie dedupe policy and would leave no follow-up.
	return river.JobSnooze(delay)
}

// ImportRetryDelay spaces the attempts of an import stopped by a transient
// rejection with the DLD-085 backoff. It returns false once the 24 h budget
// is spent.
func ImportRetryDelay(elapsed time.Duration) (time.Duration, bool) {
	return importpipeline.TransientDelay(elapsed)
}

const importPermission = "library:execute:import"

func (*Search) AuthorizeImportRetry(ctx context.Context, catalog *ent.Client, principal access.Principal, id string) error {
	r, err := catalog.Download.Query().Where(download.IDEQ(id), downloadrow.TargetsItemKind(item.KindMovie)).WithTargets().Only(ctx)
	if ent.IsNotFound(err) {
		return problem(http.StatusNotFound, "not_found", "Movie download not found.")
	}
	if err != nil {
		return err
	}
	for _, target := range r.Edges.Targets {
		movie, err := catalogrow.MovieByID(ctx, catalog, target.ItemID)
		if err != nil {
			return err
		}
		if err := moviecatalog.Authorize(ctx, catalog, principal, importPermission, movie); err != nil {
			return err
		}
	}
	roots, err := importing.JournalRootIDs(ctx, catalog, id)
	if err != nil {
		return err
	}
	for _, root := range roots {
		target, err := moviecatalog.RootTarget(ctx, catalog, root)
		if err != nil {
			return err
		}
		if err := access.AuthorizeMutation(principal, importPermission, target); err != nil {
			return err
		}
	}
	return nil
}

func (s *Search) RetryImport(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id string, version int64, requester string) (*rivertype.JobRow, error) {
	conflict := func() error {
		return problem(http.StatusConflict, "conflict", "This movie download has no import that can be retried.")
	}
	stale := func() error {
		return problem(http.StatusPreconditionFailed, "precondition_failed", "The download changed since this version.")
	}
	row, err := tx.Catalog.Download.Query().Where(download.IDEQ(id), downloadrow.TargetsItemKind(item.KindMovie)).Only(ctx)
	if err != nil {
		return nil, err
	}
	if row.Version != version {
		return nil, stale()
	}
	action, phase := "import", download.PhaseImporting
	switch {
	case row.Phase == download.PhaseImported && row.Detail == importing.CleanupConflictDetail:
		pending, err := tx.Catalog.ImportOp.Query().Where(importop.OwnerEQ(id),
			importop.StateIn(importop.StateRecorded, importop.StateCleaned)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !pending {
			return nil, conflict()
		}
		action, phase = importing.RetireCleanAction, download.PhaseImported
	case (row.Phase == download.PhaseImportBlocked || row.Phase == download.PhaseImporting) &&
		row.SourcePath != "" && row.LibraryPath != "" && row.Sha256 != "":
		if store.CheckTVDownloadResumable(row) != nil {
			return nil, conflict()
		}
	default:
		return nil, conflict()
	}
	jobs, err := s.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStatePending,
			rivertype.JobStateRetryable, rivertype.JobStateRunning).
		Where(`args ->> 'action' = @action AND args ->> 'target' = @target`, river.NamedArgs{"action": action, "target": id}))
	if err != nil {
		return nil, err
	}
	for _, job := range jobs.Jobs {
		if action == "import" || job.State == rivertype.JobStateRunning {
			return nil, problem(http.StatusConflict, "conflict", "An import job is still active for this movie download.")
		}
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, row.Phase, phase, func(update *ent.DownloadUpdateOne) {
		if action == "import" {
			update.SetDetail("operator_retry")
		}
	})
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return nil, stale()
	}
	if err != nil {
		return nil, err
	}
	movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, id)
	if err != nil {
		return nil, err
	}
	var job *rivertype.JobRow
	if len(jobs.Jobs) > 0 {
		job, err = s.store.Queue.JobRetryTx(ctx, tx.SQL, jobs.Jobs[0].ID)
	} else {
		job, err = s.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: movieID, Target: id, Owner: s.owner(),
			Requester: requester, TorrentTarget: row.TorrentTarget, UsenetTarget: row.UsenetTarget}, 0)
	}
	if err != nil {
		return nil, err
	}
	if err := store.PublishChange(ctx, tx, "activity", "download", id, "updated", updated.Version); err != nil {
		return nil, err
	}
	if err := audit.Record(identity.AuditRecord{Action: "download.import_retried", Outcome: auditevent.OutcomeOk,
		TargetType: "download", TargetID: id, Diff: map[string]any{"version": updated.Version, "jobId": strconv.FormatInt(job.ID, 10)}}); err != nil {
		return nil, err
	}
	return job, nil
}
