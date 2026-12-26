package requestapi

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// issues adapts the issue operations.
type issues struct{ core *app.App }

func (api issues) CreateIssue(ctx context.Context, req gen.CreateIssueRequestObject) (gen.CreateIssueResponseObject, error) {
	issue, err := api.core.CreateIssue(ctx, req.Params, *req.Body)
	if err != nil {
		return nil, err
	}
	return gen.CreateIssue201JSONResponse{Body: issue, Headers: gen.CreateIssue201ResponseHeaders{
		Location: httpapi.MountPath(ctx) + "/api/v1/issues/" + issue.Id}}, nil
}

func (api issues) ListIssues(ctx context.Context, req gen.ListIssuesRequestObject) (gen.ListIssuesResponseObject, error) {
	page, err := api.core.ListIssues(ctx, req.Params)
	return gen.ListIssues200JSONResponse(page), err
}

func (api issues) GetIssue(ctx context.Context, req gen.GetIssueRequestObject) (gen.GetIssueResponseObject, error) {
	issue, err := api.core.GetIssue(ctx, req.Id)
	return gen.GetIssue200JSONResponse(issue), err
}

func (api issues) ListIssueComments(ctx context.Context, req gen.ListIssueCommentsRequestObject) (gen.ListIssueCommentsResponseObject, error) {
	list, err := api.core.ListIssueComments(ctx, req.Id)
	return gen.ListIssueComments200JSONResponse(list), err
}

func (api issues) CreateIssueComment(ctx context.Context, req gen.CreateIssueCommentRequestObject) (gen.CreateIssueCommentResponseObject, error) {
	comment, err := api.core.CreateIssueComment(ctx, req.Id, req.Params, *req.Body)
	return gen.CreateIssueComment201JSONResponse(comment), err
}

func (api issues) ResolveIssue(ctx context.Context, req gen.ResolveIssueRequestObject) (gen.ResolveIssueResponseObject, error) {
	issue, err := api.core.SetIssueStatus(ctx, req.Id, req.Params.IdempotencyKey, true)
	return gen.ResolveIssue200JSONResponse(issue), err
}

func (api issues) ReopenIssue(ctx context.Context, req gen.ReopenIssueRequestObject) (gen.ReopenIssueResponseObject, error) {
	issue, err := api.core.SetIssueStatus(ctx, req.Id, req.Params.IdempotencyKey, false)
	return gen.ReopenIssue200JSONResponse(issue), err
}
