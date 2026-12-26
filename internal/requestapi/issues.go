package requestapi

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	wire "github.com/gpdl49/bonnyread/internal/httpapi/stagedcontract"
)

// issues adapts the issue operations (api/openapi/p1-issues.yaml).
type issues struct{ core *app.App }

func (api issues) CreateIssue(ctx context.Context, req wire.CreateIssueRequestObject) (wire.CreateIssueResponseObject, error) {
	issue, err := api.core.CreateIssue(ctx, req.Params, *req.Body)
	if err != nil {
		return nil, err
	}
	return wire.CreateIssue201JSONResponse{Body: issue, Headers: wire.CreateIssue201ResponseHeaders{
		Location: httpapi.MountPath(ctx) + "/api/v1/issues/" + issue.Id}}, nil
}

func (api issues) ListIssues(ctx context.Context, req wire.ListIssuesRequestObject) (wire.ListIssuesResponseObject, error) {
	page, err := api.core.ListIssues(ctx, req.Params)
	return wire.ListIssues200JSONResponse(page), err
}

func (api issues) GetIssue(ctx context.Context, req wire.GetIssueRequestObject) (wire.GetIssueResponseObject, error) {
	issue, err := api.core.GetIssue(ctx, req.Id)
	return wire.GetIssue200JSONResponse(issue), err
}

func (api issues) ListIssueComments(ctx context.Context, req wire.ListIssueCommentsRequestObject) (wire.ListIssueCommentsResponseObject, error) {
	list, err := api.core.ListIssueComments(ctx, req.Id)
	return wire.ListIssueComments200JSONResponse(list), err
}

func (api issues) CreateIssueComment(ctx context.Context, req wire.CreateIssueCommentRequestObject) (wire.CreateIssueCommentResponseObject, error) {
	comment, err := api.core.CreateIssueComment(ctx, req.Id, req.Params, *req.Body)
	return wire.CreateIssueComment201JSONResponse(comment), err
}

func (api issues) ResolveIssue(ctx context.Context, req wire.ResolveIssueRequestObject) (wire.ResolveIssueResponseObject, error) {
	issue, err := api.core.SetIssueStatus(ctx, req.Id, req.Params.IdempotencyKey, true)
	return wire.ResolveIssue200JSONResponse(issue), err
}

func (api issues) ReopenIssue(ctx context.Context, req wire.ReopenIssueRequestObject) (wire.ReopenIssueResponseObject, error) {
	issue, err := api.core.SetIssueStatus(ctx, req.Id, req.Params.IdempotencyKey, false)
	return wire.ReopenIssue200JSONResponse(issue), err
}
