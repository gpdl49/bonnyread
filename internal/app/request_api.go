package app

import (
	"context"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type RequestResult = requestapi.RequestResult

func (app *App) RequestAPI() requestapi.RequestsBackend { return app.requestBackend }

func (app *App) CreateUserRequest(ctx context.Context, params gen.CreateUserRequestParams, body gen.CreateUserRequest) (RequestResult, error) {
	return app.requestBackend.CreateUserRequest(ctx, params, body)
}

func (app *App) GetUserRequest(ctx context.Context, id string, params gen.GetUserRequestParams) (RequestResult, error) {
	return app.requestBackend.GetUserRequest(ctx, id, params)
}

func (app *App) ApproveUserRequest(ctx context.Context, id string, params gen.ApproveUserRequestParams, body *gen.ApproveRequest) (RequestResult, error) {
	return app.requestBackend.ApproveUserRequest(ctx, id, params, body)
}

func (app *App) DeclineUserRequest(ctx context.Context, id string, params gen.DeclineUserRequestParams, body *gen.DeclineRequest) (RequestResult, error) {
	return app.requestBackend.DeclineUserRequest(ctx, id, params, body)
}

func (app *App) WithdrawUserRequest(ctx context.Context, id string, params gen.WithdrawUserRequestParams) (RequestResult, error) {
	return app.requestBackend.WithdrawUserRequest(ctx, id, params)
}

func (app *App) RetryUserRequest(ctx context.Context, id string, params gen.RetryUserRequestParams) (RequestResult, error) {
	return app.requestBackend.RetryUserRequest(ctx, id, params)
}

func (app *App) ListUserRequests(ctx context.Context, params gen.ListUserRequestsParams) (gen.RequestPage, error) {
	return app.requestBackend.ListUserRequests(ctx, params)
}

func (app *App) GetMyRequestQuota(ctx context.Context) (gen.RequestQuotas, error) {
	return app.requestBackend.GetMyRequestQuota(ctx)
}

func (app *App) GetUserRequestQuota(ctx context.Context, id string) (gen.RequestQuotas, error) {
	return app.requestBackend.GetUserRequestQuota(ctx, id)
}

func (app *App) ListMyRequestSlots(ctx context.Context, kind string) (gen.RequestSlotList, error) {
	return app.requestBackend.ListMyRequestSlots(ctx, kind)
}

func (app *App) ReadRequestQuotaSetting(ctx context.Context, target requestapi.RequestQuotaTarget) (gen.ConfiguredRequestQuota, error) {
	return app.requestBackend.ReadRequestQuotaSetting(ctx, target)
}

func (app *App) WriteRequestQuotaSetting(ctx context.Context, target requestapi.RequestQuotaTarget, setting *gen.RequestQuotaSetting) (gen.ConfiguredRequestQuota, error) {
	return app.requestBackend.WriteRequestQuotaSetting(ctx, target, setting)
}

func (app *App) ReadSlotRequestRights(ctx context.Context, id string) (gen.SlotRequestRights, error) {
	return app.requestBackend.ReadSlotRequestRights(ctx, id)
}

func (app *App) WriteSlotRequestRights(ctx context.Context, id string, setting gen.SlotRequestRightsSetting) (gen.SlotRequestRights, error) {
	return app.requestBackend.WriteSlotRequestRights(ctx, id, setting)
}

func (app *App) CreateIssue(ctx context.Context, params gen.CreateIssueParams, body gen.CreateIssue) (gen.Issue, error) {
	return app.requestBackend.CreateIssue(ctx, params, body)
}

func (app *App) ListIssues(ctx context.Context, params gen.ListIssuesParams) (gen.IssuePage, error) {
	return app.requestBackend.ListIssues(ctx, params)
}

func (app *App) GetIssue(ctx context.Context, raw string) (gen.Issue, error) {
	return app.requestBackend.GetIssue(ctx, raw)
}

func (app *App) ListIssueComments(ctx context.Context, raw string) (gen.IssueCommentList, error) {
	return app.requestBackend.ListIssueComments(ctx, raw)
}

func (app *App) CreateIssueComment(ctx context.Context, raw string, params gen.CreateIssueCommentParams, body gen.CreateIssueComment) (gen.IssueComment, error) {
	return app.requestBackend.CreateIssueComment(ctx, raw, params, body)
}

func (app *App) SetIssueStatus(ctx context.Context, raw string, key *gen.IdempotencyKey, resolve bool) (gen.Issue, error) {
	return app.requestBackend.SetIssueStatus(ctx, raw, key, resolve)
}

func (app *App) setupRequests() {
	app.requests = requestpolicy.NewService(app.store, app.auditTransact,
		func(ctx context.Context, permission string, work func(*store.Tx, *identity.AuditSink, *ent.User) error) error {
			return app.credentials.UserChange(ctx, permission, work)
		}, app.clock,
		requestpolicy.KindActions{
			LookupExternal:  app.resolveRequestTarget,
			CheckSupport:    checkRequestSupport,
			ResolveApproval: resolveRequestApproval,
			ApplyPending:    app.applyPendingRequest,
			CheckRetry:      checkRequestRetry,
			ApplyApproved:   app.applyApprovedRequest,
			InspectRoot:     requestRootIssue,
		}, requestpolicy.DiscoverySources{Search: app.searchRequestMetadata, Resolve: app.resolveRequestMetadata}, requestapi.WireFormat(),
	)
	app.requestBackend = requestapi.NewServiceBackend(app.requests, app.AuditDenied)
}

func (app *App) getRequestJob(ctx context.Context, job *rivertype.JobRow) (httpapi.Reply, error) {
	id, decider, err := app.requests.ReadFulfilmentJob(ctx, requestPrincipal(ctx), job)
	if err != nil {
		return httpapi.Reply{}, requestapi.DomainProblem(err)
	}
	body := jobBody(job)
	body["type"], body["createdBy"] = job.Kind, decider
	body["target"] = map[string]string{"type": "request", "id": id}
	return response(200, body)
}

func requestRootIssue(folder *ent.RootFolder) string {
	issue, _ := inspectRoot(folder)
	return string(issue)
}

func (app *App) SearchRequestableTV(ctx context.Context, query string) (gen.TVDiscoveryResults, error) {
	return app.requestBackend.SearchRequestableTV(ctx, query)
}

func (app *App) GetTVRequestTarget(ctx context.Context, id, slot string) (gen.TVRequestTarget, error) {
	return app.requestBackend.GetTVRequestTarget(ctx, id, slot)
}
