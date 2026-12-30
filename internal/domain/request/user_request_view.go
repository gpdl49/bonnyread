package request

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// requestViews adds the progress of requests that the caller may already read.
func (app *Service) requestProgressRows(ctx context.Context, tx *store.Tx, rows []*ent.Intent) ([]*RequestFulfilment, error) {
	views := make([]*RequestFulfilment, len(rows))
	var deferred []string
	for _, row := range rows {
		if row.Status == intent.StatusApproved && row.FulfilledAt == nil && row.FulfilmentRootID != nil {
			deferred = append(deferred, "'"+strconv.FormatInt(row.ID, 10)+"'")
		}
	}
	// A request has at most one unfinished job. Without one, its newest counts.
	jobs := make(map[int64]*rivertype.JobRow, len(deferred))
	if len(deferred) > 0 {
		params := river.NewJobListParams().Kinds(FulfilArgs{}.Kind()).First(1000).
			Where("args ->> 'requestId' IN (" + strings.Join(deferred, ",") + ")")
		for {
			page, err := app.store.Queue.JobListTx(ctx, tx.SQL, params)
			if err != nil {
				return nil, err
			}
			for _, job := range page.Jobs {
				var args FulfilArgs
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
	for i, row := range rows {
		if row.Status == intent.StatusApproved {
			views[i] = requestProgress(row, jobs[row.ID])
		}
	}
	return views, nil
}

// requestProgress reports an approved request. Its job's state decides whether
// anything will still happen, and the job's output says why it has not yet.
func requestProgress(row *ent.Intent, job *rivertype.JobRow) *RequestFulfilment {
	if row.FulfilledAt != nil {
		return &RequestFulfilment{State: RequestFulfilmentFulfilled}
	}
	report := func(reason model.RequestFulfilmentReason) *RequestFulfilment {
		out := &RequestFulfilment{State: FulfilmentState(reason), Reason: &reason}
		if job != nil {
			id := strconv.FormatInt(job.ID, 10)
			out.JobId = &id
		}
		return out
	}
	if job == nil {
		return report(model.RequestFulfilmentReasonJobMissing)
	}
	switch job.State {
	case rivertype.JobStateDiscarded:
		return report(model.RequestFulfilmentReasonJobDiscarded)
	case rivertype.JobStateCancelled, rivertype.JobStateCompleted:
		return report(model.RequestFulfilmentReasonJobMissing)
	}
	// Jobs queued before reasons were recorded have no output until they run.
	var output requestFulfilOutput
	if json.Unmarshal(job.Output(), &output) != nil || !output.Reason.Valid() {
		return report(model.RequestFulfilmentReasonQueued)
	}
	return report(output.Reason)
}

func FulfilmentState(reason model.RequestFulfilmentReason) RequestFulfilmentState {
	switch reason {
	case model.RequestFulfilmentReasonQueued, model.RequestFulfilmentReasonMetadataIncomplete, model.RequestFulfilmentReasonStorageUnavailable, model.RequestFulfilmentReasonTemporaryError:
		return RequestFulfilmentWaiting
	case model.RequestFulfilmentReasonJobDiscarded, model.RequestFulfilmentReasonJobMissing:
		return RequestFulfilmentStopped
	default:
		return RequestFulfilmentBlocked
	}
}
