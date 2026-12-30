package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/jobs"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/riverqueue/river/rivertype"
)

func (app *App) listJobs(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	p := requestPrincipal(ctx)
	var reply httpapi.Reply
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		visible, cancel, err := app.jobAccess(ctx, tx.Catalog, p)
		if err != nil {
			return err
		}
		page, err := jobs.List(ctx, app.store, tx, visible, cancel, call.JobFilter, p.UserID, call.Cursor, call.Limit, call.Count)
		if errors.Is(err, jobs.ErrCursor) {
			return problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this job list.")
		}
		if err != nil {
			return err
		}
		items := make([]map[string]any, 0, len(page.Items))
		for _, job := range page.Items {
			body, err := app.jobResource(ctx, tx, job)
			if err != nil {
				return err
			}
			items = append(items, body)
		}
		body := map[string]any{"items": items, "nextCursor": page.NextCursor}
		if page.TotalCount != nil {
			body["totalCount"] = *page.TotalCount
		}
		reply, err = response(http.StatusOK, body)
		return err
	})
	return reply, err
}

func getJobID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || raw != jobs.ID(id) {
		return 0, missingJob()
	}
	return id, nil
}

func missingJob() error {
	return problem(http.StatusNotFound, "not_found", "Job not found.")
}

func (app *App) getJob(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	id, err := getJobID(call.JobID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	var reply httpapi.Reply
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		job, err := app.visibleJob(ctx, tx, requestPrincipal(ctx), id)
		if err != nil {
			return err
		}
		body, err := app.jobResource(ctx, tx, job)
		if err != nil {
			return err
		}
		reply, err = response(http.StatusOK, body)
		return err
	})
	return reply, err
}

func (app *App) visibleJob(ctx context.Context, tx *store.Tx, p access.Principal, id int64) (jobs.Row, error) {
	visible, cancel, err := app.jobAccess(ctx, tx.Catalog, p)
	if err != nil {
		return jobs.Row{}, err
	}
	job, err := jobs.Get(ctx, app.store, tx, visible, cancel, id)
	if errors.Is(err, rivertype.ErrNotFound) {
		return jobs.Row{}, missingJob()
	}
	return job, err
}

func (app *App) jobResource(ctx context.Context, tx *store.Tx, job jobs.Row) (map[string]any, error) {
	targetType := ""
	if job.Kind == (workArgs{}).Kind() {
		targetType = jobBody(job.JobRow)["target"].(map[string]string)["type"]
	} else if job.TargetID != "" {
		switch job.Kind {
		case "request_fulfil":
			targetType = "request"
		case "tv_pack_submission", "tv_pack_import":
			targetType = "tv_download"
		case "library_scan":
			targetType = "root_folder"
		case "health.run":
			targetType = "health_check"
		case "indexer_rss", "indexer_caps":
			targetType = "indexer"
		default:
			targetType = "resource"
		}
	}
	state, queueState := jobs.States(job.State)
	effect, refusal, err := app.jobCancellation(ctx, tx, job)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"id": jobs.ID(job.ID), "type": job.Type, "state": state, "queueState": queueState,
		"createdAt": job.CreatedAt, "startedAt": job.AttemptedAt, "finishedAt": job.FinalizedAt,
		"scheduledAt": job.ScheduledAt, "createdBy": job.CreatedBy,
		"target": map[string]string{"type": targetType, "id": job.TargetID}, "progress": map[string]any{},
		"attempt": job.Attempt, "maxAttempts": job.MaxAttempts,
		"cancellationRequested": jobs.CancellationRequested(job.JobRow), "canCancel": refusal == "",
	}
	if effect != "" {
		body["cancelEffect"] = effect
	}
	if refusal != "" {
		body["cancelReason"] = refusal
	}
	if last := jobs.LastError(job.JobRow); last != "" {
		body["lastError"] = last
	}
	return body, nil
}

func (app *App) cancelJob(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	p := requestPrincipal(ctx)
	id, err := getJobID(call.JobID)
	if err != nil {
		if auditErr := app.AuditDenied(ctx, call.Operation, "job.cancel"); auditErr != nil {
			return httpapi.Reply{}, auditErr
		}
		return httpapi.Reply{}, err
	}
	key := "job.cancel/" + identity.TokenHash(p.UserID+"\x00"+call.IdempotencyKey)
	var reply httpapi.Reply
	var denied error
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		refuse := func(jobID string, err error) error {
			denied = err
			return audit.Record(identity.AuditRecord{
				Action: "job.cancel", OperationID: call.Operation, TargetType: "job", TargetID: jobID, Outcome: auditevent.OutcomeDenied,
			})
		}
		job, err := app.visibleJob(ctx, tx, p, id)
		var requestErr *httpapi.Problem
		if errors.As(err, &requestErr) && requestErr.Status == http.StatusNotFound {
			return refuse("", missingJob())
		}
		if err != nil {
			return err
		}
		if !job.MayCancel {
			return refuse(call.JobID, problem(http.StatusForbidden, "forbidden", "You do not have permission to cancel this job."))
		}
		prior, err := tx.Catalog.Operation.Get(ctx, key)
		switch {
		case err == nil && time.Since(prior.CreatedAt) < 24*time.Hour:
			if prior.RequestHash != call.RequestHash {
				return refuse(call.JobID, problem(422, "idempotency_key_reused", "This idempotency key was used for another request."))
			}
			// PostgreSQL JSONB changes whitespace and key order. Serialize the
			// stored resource the same way as the original success response.
			var body map[string]any
			if err := json.Unmarshal(prior.Response, &body); err != nil {
				return err
			}
			reply, err = response(prior.Status, body)
			reply.Replayed = true
			return err
		case err == nil:
			if err := tx.Catalog.Operation.DeleteOneID(prior.ID).Exec(ctx); err != nil {
				return err
			}
		case !ent.IsNotFound(err):
			return err
		}
		// Check visibility first, then serialize with River completion.
		// Re-read the state under the row lock before deciding the outcome.
		if err := jobs.Lock(ctx, tx, id); errors.Is(err, rivertype.ErrNotFound) {
			return refuse("", missingJob())
		} else if err != nil {
			return err
		}
		job.JobRow, err = app.store.Queue.JobGetTx(ctx, tx.SQL, id)
		if err != nil {
			return err
		}
		_, reason, err := app.jobCancellation(ctx, tx, job)
		if err != nil {
			return err
		}
		if jobs.Finished(job.State) {
			return refuse(call.JobID, problem(http.StatusConflict, "conflict", reason))
		}
		if reason != "" && !jobs.CancellationRequested(job.JobRow) {
			return refuse(call.JobID, problem(http.StatusConflict, "conflict", reason))
		}
		if !jobs.CancellationRequested(job.JobRow) {
			job.JobRow, err = app.store.Queue.JobCancelTx(ctx, tx.SQL, id)
			if err != nil {
				return err
			}
			if err := app.cancelJobDomain(ctx, tx, job); err != nil {
				return err
			}
			state, _ := jobs.States(job.State)
			if err := tx.Publish(ctx, "jobs", "job", map[string]any{"type": "job", "id": call.JobID, "state": state}); err != nil {
				return err
			}
		}
		body, err := app.jobResource(ctx, tx, job)
		if err != nil {
			return err
		}
		reply, err = response(http.StatusOK, body)
		if err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{
			Action: "job.cancel", OperationID: call.Operation, TargetType: "job", TargetID: call.JobID, Outcome: auditevent.OutcomeOk,
		}); err != nil {
			return err
		}
		return tx.Catalog.Operation.Create().SetID(key).SetRequestHash(call.RequestHash).SetStatus(reply.Status).
			SetLocation("").SetResponse(reply.Body).Exec(ctx)
	})
	if err == nil {
		err = denied
	}
	return reply, err
}

func (app *App) jobCancellation(ctx context.Context, tx *store.Tx, job jobs.Row) (effect, refusal string, err error) {
	switch {
	case jobs.Finished(job.State):
		return "", "This job has finished.", nil
	case jobs.CancellationRequested(job.JobRow):
		return "", "Cancellation has already been requested.", nil
	case !job.MayCancel:
		return "", "You do not have permission to cancel this job.", nil
	}
	running := job.State == rivertype.JobStateRunning
	switch {
	case job.Kind == "first_live":
		switch job.Type {
		case "search", workflow.TVSearchAction, tvSeasonSearchAction:
			return "Stop this search without publishing new results.", "", nil
		case "reindex":
			return "Stop this reindex run.", "", nil
		case "submit", tvSubmitAction:
			return "Stop this grab. If the add may have reached the client, the download remains held for observation.", "", nil
		case tvImportAction:
			return app.jobTVImportCancellation(ctx, tx, job.TargetID)
		case "import":
			return "", "Movie imports cannot be retried from their saved journal.", nil
		default:
			return "", "This job is needed to finish the download or its cleanup.", nil
		}
	case job.Kind == "tv_pack_submission":
		return "Stop this grab. If the add may have reached the client, the reservation stays held for observation.", "", nil
	case job.Kind == "tv_pack_import":
		return "", "A partially imported pack needs its existing recovery workflow.", nil
	case job.Kind == "request_fulfil":
		return "", "Manage fulfilment from the request.", nil
	case job.Kind == "indexer_dispatch", job.Kind == "indexer_rss",
		job.Kind == "backlog_rule", job.Kind == "search_queue_dispatch", job.Kind == "download_client_poll":
		return "Skip this run. Future runs keep their schedule.", "", nil
	case job.Kind == "housekeeping.run", job.Kind == "housekeeping.task", job.Kind == "health.run",
		job.Kind == "health.prune", job.Kind == "audit_prune", job.Kind == "login_throttle_prune",
		job.Kind == "tv_import_recovery", job.Kind == "indexer_automatic_search",
		job.Kind == "alerts.tick", job.Kind == "pcd_schedule", job.Kind == "pcd_defaults",
		job.Kind == "definitions_follow", job.Kind == "mapping_datasets_follow",
		job.Kind == "metadata_refresh_plan", job.Kind == "metadata_refresh", job.Kind == "download_orphan_cleanup":
		if running {
			return "", "This run has started and needs to finish its writes.", nil
		}
		return "Skip this run. Future runs keep their schedule.", "", nil
	case job.Kind == "library_scan":
		if running || job.TargetID != "" {
			return "", "Manage this root scan from Library scans.", nil
		}
		return "Skip this scheduling pass. Future scans keep their schedule.", "", nil
	case job.Kind == "definitions_update", job.Kind == "mapping_dataset_update", job.Kind == "import_list_sync", job.Kind == "backup_archive":
		var metadata struct {
			Schedule string `json:"schedule"`
		}
		if !running && json.Unmarshal(job.Metadata, &metadata) == nil && metadata.Schedule != "" {
			return "Skip this run. Future runs keep their schedule.", "", nil
		}
		return "", "This job needs to finish its update.", nil
	default:
		return "", "This job needs to finish or recover through its own workflow.", nil
	}
}

func (app *App) jobTVImportCancellation(ctx context.Context, tx *store.Tx, id string) (string, string, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if ent.IsNotFound(err) {
		return "", "The download no longer exists.", nil
	}
	if err != nil {
		return "", "", err
	}
	if row.Phase != download.PhaseImporting || row.RootFolderID == nil || row.SourcePath == "" || row.LibraryPath == "" || row.Sha256 == "" ||
		store.CheckTVDownloadResumable(row) != nil {
		return "", "This import has no retryable file journal.", nil
	}
	targets, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).
		WithItemSlot(func(q *ent.ItemSlotQuery) { q.WithItem() }).All(ctx)
	if err != nil {
		return "", "", err
	}
	if len(targets) != 1 || len(targets[0].Retire) != 0 || targets[0].Edges.ItemSlot == nil ||
		targets[0].Edges.ItemSlot.Coverage == itemslot.CoverageComplete ||
		targets[0].Edges.ItemSlot.Edges.Item == nil || string(targets[0].Edges.ItemSlot.Edges.Item.CatalogState) == "tombstoned" {
		return "", "This import may be replacing an existing file or has multiple targets.", nil
	}
	return "Stop this import and keep its files and journal. You can retry it from Downloads.", "", nil
}

func (app *App) cancelJobDomain(ctx context.Context, tx *store.Tx, job jobs.Row) error {
	switch job.Type {
	case "search":
		return tx.Catalog.Search.Update().Where(search.IDEQ(job.TargetID), search.StateEQ(search.StateQueued)).SetState(search.StateFailed).Exec(ctx)
	case workflow.TVSearchAction:
		return tx.Catalog.TVSearch.Update().Where(tvsearch.IDEQ(job.TargetID), tvsearch.StateEQ(tvsearch.StateQueued)).SetState(tvsearch.StateFailed).Exec(ctx)
	case "submit", tvSubmitAction, "tv_pack_submission":
		return app.cancelJobGrab(ctx, tx, job)
	case tvImportAction:
		row, err := tx.Catalog.Download.Get(ctx, job.TargetID)
		if err != nil {
			return err
		}
		updated, _, err := tvcatalog.RecordTVObservation(ctx, tx, row.ID, row.Version, store.TVObservation{
			Phase: download.PhaseImportBlocked, Detail: "import_cancelled",
		})
		if err != nil {
			return err
		}
		return tv.PublishDownload(ctx, tx, updated, "updated")
	default:
		return nil
	}
}

func (app *App) cancelJobGrab(ctx context.Context, tx *store.Tx, job jobs.Row) error {
	row, err := tx.Catalog.Download.Get(ctx, job.TargetID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || row.Phase != download.PhaseSubmitting {
		return err
	}
	phase, detail := download.PhaseAbandoned, "grab_cancelled"
	if row.AddIntent {
		phase, detail = download.PhaseSubmissionUnknown, "add_response_unknown"
	}
	row, err = downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, phase, func(update *ent.DownloadUpdateOne) {
		update.SetDetail(detail)
	})
	if err != nil {
		return err
	}
	if row.AddIntent && job.Kind == (workArgs{}).Kind() {
		var args workArgs
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			return err
		}
		args.Action = "observe"
		if job.Type == tvSubmitAction {
			args.Action = tvObserveAction
		}
		// Observation only: the durable AddIntent remains set.
		if _, err := app.enqueue(ctx, tx, args, observationDelay); err != nil {
			return err
		}
	}
	if phase == download.PhaseAbandoned {
		if err := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.DownloadIDEQ(row.ID),
			downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).SetOutcome(downloadtarget.OutcomeSkipped).Exec(ctx); err != nil {
			return err
		}
	}
	if job.Type == "submit" {
		return publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version)
	}
	return tv.PublishDownload(ctx, tx, row, "updated")
}

func (app *App) jobEventVisible(ctx context.Context, p access.Principal, event httpapi.Event) (bool, error) {
	var change struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(event.Data, &change); err != nil {
		return false, nil
	}
	id, err := getJobID(change.ID)
	if err != nil {
		return false, nil
	}
	var found bool
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		_, err := app.visibleJob(ctx, tx, p, id)
		var hidden *httpapi.Problem
		if errors.As(err, &hidden) && hidden.Status == http.StatusNotFound {
			return nil
		}
		found = err == nil
		return err
	})
	return found, err
}
