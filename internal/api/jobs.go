package api

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/jobs"
)

func (s *server) ListJobs(ctx context.Context, req gen.ListJobsRequestObject) (gen.ListJobsResponseObject, error) {
	params := req.Params
	filter := jobs.Filter{State: string(deref(params.State)), Type: deref(params.Type),
		TargetID: deref(params.TargetId), CreatedBy: deref(params.CreatedBy)}
	return s.execute(ctx, Call{JobFilter: filter, Cursor: deref(params.Cursor),
		Limit: deref(params.Limit), Count: params.Include != nil}, http.StatusOK, false, false)
}

func (s *server) CancelJob(ctx context.Context, req gen.CancelJobRequestObject) (gen.CancelJobResponseObject, error) {
	return s.execute(ctx, Call{JobID: req.JobId, IdempotencyKey: req.Params.IdempotencyKey}, http.StatusOK, true, false)
}

func (r replyResponse) VisitListJobsResponse(w http.ResponseWriter) error  { return r.write(w) }
func (r replyResponse) VisitCancelJobResponse(w http.ResponseWriter) error { return r.write(w) }
