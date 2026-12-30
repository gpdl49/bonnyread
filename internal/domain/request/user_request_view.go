package request

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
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

// getRequestJob returns a fulfilment job to principals who may also read its
// request. To anyone else, the job looks absent.
func (app *Service) ReadFulfilmentJob(ctx context.Context, principal access.Principal, job *rivertype.JobRow) (requestID, decider string, err error) {
	absent := problem(404, "not_found", "Job not found")
	var args FulfilArgs
	if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
		return "", "", err
	}
	id := strconv.FormatInt(args.RequestID, 10)
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, target, err := RequestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := AuthorizeRequestRead(principal, target); err != nil {
			if errors.As(err, new(*access.Denial)) {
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
		return "", "", err
	}
	// A job that somebody queued again is theirs, not the decider's.
	var metadata requestFulfilMetadata
	if json.Unmarshal(job.Metadata, &metadata) == nil && metadata.RetriedBy != "" {
		decider = metadata.RetriedBy
	}
	return id, decider, nil
}
