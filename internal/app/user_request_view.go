package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// requestView is a request with the progress of its fulfilment, which is nil
// unless the request is approved.
type requestView struct {
	row        *ent.Intent
	fulfilment *gen.RequestFulfilment
}

func (v requestView) resource() (gen.UserRequest, error) {
	out, err := requestResource(v.row)
	out.Fulfilment = v.fulfilment
	return out, err
}

// tag is the version of the whole representation. The progress is read from
// the job, so a change of reason does not touch the row's own version.
func (v requestView) tag() string {
	tag := requestTag(v.row)
	if v.fulfilment == nil || v.fulfilment.Reason == nil {
		return tag
	}
	return strings.TrimSuffix(tag, `"`) + "-" + string(*v.fulfilment.Reason) + `"`
}

func (app *App) requestView(ctx context.Context, tx *store.Tx, row *ent.Intent) (requestView, error) {
	views, err := app.requestViews(ctx, tx, []*ent.Intent{row})
	if err != nil {
		return requestView{}, err
	}
	return views[0], nil
}

// requestViews adds the progress of requests that the caller may already read.
func (app *App) requestViews(ctx context.Context, tx *store.Tx, rows []*ent.Intent) ([]requestView, error) {
	views := make([]requestView, len(rows))
	var deferred []string
	for i, row := range rows {
		views[i].row = row
		if row.Status == intent.StatusApproved && row.FulfilledAt == nil && row.FulfilmentRootID != nil {
			deferred = append(deferred, "'"+strconv.FormatInt(row.ID, 10)+"'")
		}
	}
	// A request has at most one unfinished job. Without one, its newest counts.
	jobs := make(map[int64]*rivertype.JobRow, len(deferred))
	if len(deferred) > 0 {
		params := river.NewJobListParams().Kinds(requestFulfilArgs{}.Kind()).First(1000).
			Where("args ->> 'requestId' IN (" + strings.Join(deferred, ",") + ")")
		for {
			page, err := app.store.Queue.JobListTx(ctx, tx.SQL, params)
			if err != nil {
				return nil, err
			}
			for _, job := range page.Jobs {
				var args requestFulfilArgs
				if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
					return nil, err
				}
				if seen := jobs[args.RequestID]; seen == nil || (job.FinalizedAt == nil && seen.FinalizedAt != nil) ||
					((job.FinalizedAt == nil) == (seen.FinalizedAt == nil) && job.ID > seen.ID) {
					jobs[args.RequestID] = job
				}
			}
			if len(page.Jobs) < 1000 {
				break
			}
			params = params.After(page.LastCursor)
		}
	}
	for i := range views {
		if row := views[i].row; row.Status == intent.StatusApproved {
			views[i].fulfilment = requestProgress(row, jobs[row.ID])
		}
	}
	return views, nil
}

// requestProgress reports an approved request. Its job's state decides whether
// anything will still happen, and the job's output says why it has not yet.
func requestProgress(row *ent.Intent, job *rivertype.JobRow) *gen.RequestFulfilment {
	if row.FulfilledAt != nil {
		return &gen.RequestFulfilment{State: gen.RequestFulfilmentFulfilled}
	}
	report := func(reason gen.RequestFulfilmentReason) *gen.RequestFulfilment {
		out := &gen.RequestFulfilment{State: reasonState(reason), Reason: &reason}
		if job != nil {
			id := strconv.FormatInt(job.ID, 10)
			out.JobId = &id
		}
		return out
	}
	if job == nil {
		return report(gen.RequestFulfilmentReasonJobMissing)
	}
	switch job.State {
	case rivertype.JobStateDiscarded:
		return report(gen.RequestFulfilmentReasonJobDiscarded)
	case rivertype.JobStateCancelled, rivertype.JobStateCompleted:
		return report(gen.RequestFulfilmentReasonJobMissing)
	}
	// Jobs queued before reasons were recorded have no output until they run.
	var output requestFulfilOutput
	if json.Unmarshal(job.Output(), &output) != nil || !output.Reason.Valid() {
		return report(gen.RequestFulfilmentReasonQueued)
	}
	return report(output.Reason)
}

func reasonState(reason gen.RequestFulfilmentReason) gen.RequestFulfilmentState {
	switch reason {
	case gen.RequestFulfilmentReasonQueued, gen.RequestFulfilmentReasonMetadataIncomplete, gen.RequestFulfilmentReasonStorageUnavailable, gen.RequestFulfilmentReasonTemporaryError:
		return gen.RequestFulfilmentWaiting
	case gen.RequestFulfilmentReasonJobDiscarded, gen.RequestFulfilmentReasonJobMissing:
		return gen.RequestFulfilmentStopped
	default:
		return gen.RequestFulfilmentBlocked
	}
}

// getRequestJob returns a fulfilment job to principals who may also read its
// request. To anyone else, the job looks absent.
func (app *App) getRequestJob(ctx context.Context, job *rivertype.JobRow) (httpapi.Reply, error) {
	absent := problem(404, "not_found", "Job not found")
	var args requestFulfilArgs
	if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
		return httpapi.Reply{}, err
	}
	id := strconv.FormatInt(args.RequestID, 10)
	var decider string
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := httpapi.AuthorizeRequestRead(requestPrincipal(ctx), target); err != nil {
			if errors.As(err, new(*httpapi.Problem)) {
				return absent
			}
			return err
		}
		if row.DecidedBy != nil {
			decider = *row.DecidedBy
		}
		return nil
	})
	if err != nil {
		return httpapi.Reply{}, err
	}
	// A job that somebody queued again is theirs, not the decider's.
	var metadata requestFulfilMetadata
	if json.Unmarshal(job.Metadata, &metadata) == nil && metadata.RetriedBy != "" {
		decider = metadata.RetriedBy
	}
	body := jobBody(job)
	body["type"], body["createdBy"] = job.Kind, decider
	body["target"] = map[string]string{"type": "request", "id": id}
	return response(200, body)
}
