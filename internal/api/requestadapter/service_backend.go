package requestadapter

import (
	"context"
	"errors"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request"
)

// ServiceBackend translates the request service's typed inputs, results and
// post-rollback denials to the HTTP contract.
type ServiceBackend struct {
	service     *request.Service
	auditDenied func(context.Context, string, string) error
}

func NewServiceBackend(service *request.Service, auditDenied func(context.Context, string, string) error) *ServiceBackend {
	return &ServiceBackend{service: service, auditDenied: auditDenied}
}

func principal(ctx context.Context) access.Principal {
	p := api.RequestMetaFrom(ctx).Principal
	if !p.Authenticated() {
		p.Assignments = []access.Assignment{}
		p.Grants = nil
	}
	return p
}

func (b *ServiceBackend) responseError(ctx context.Context, operation string, err error) error {
	return RecordDenied(ctx, b.auditDenied, operation, DomainProblem(err))
}

func (b *ServiceBackend) scopeProblem(ctx context.Context, err error) error {
	if denied, ok := errors.AsType[*access.ScopeDenied](err); ok {
		if auditErr := b.auditDenied(ctx, api.RequestMetaFrom(ctx).Operation, denied.Permission); auditErr != nil {
			return auditErr
		}
		return &api.Problem{Status: 403, Code: "forbidden", Detail: denied.Detail}
	}
	return DomainProblem(api.IdentityProblem(err))
}

func requestResult(v request.RequestResult) RequestResult {
	return RequestResult{Body: mapPointer(v.Body, fromUserRequest), ETag: v.ETag, Replayed: v.Replayed, NotModified: v.NotModified}
}

func (b *ServiceBackend) CreateUserRequest(ctx context.Context, params gen.CreateUserRequestParams, body gen.CreateUserRequest) (RequestResult, error) {
	input := toCreateUserRequest(body)
	scope, external, err := requestScope(input)
	if err != nil {
		return RequestResult{}, err
	}
	out, err := b.service.CreateUserRequest(ctx, principal(ctx), params.IdempotencyKey, scope, external, input)
	return requestResult(out), b.responseError(ctx, "createUserRequest", err)
}

func (b *ServiceBackend) GetUserRequest(ctx context.Context, id string, params gen.GetUserRequestParams) (RequestResult, error) {
	out, err := b.service.GetUserRequest(ctx, principal(ctx), id, optionalVersionMatch(params.IfNoneMatch))
	return requestResult(out), b.responseError(ctx, "getUserRequest", err)
}

func (b *ServiceBackend) ApproveUserRequest(ctx context.Context, id string, params gen.ApproveUserRequestParams, body *gen.ApproveRequest) (RequestResult, error) {
	conditions := request.WriteConditions{IdempotencyKey: params.IdempotencyKey, Matches: versionMatch(params.IfMatch, false)}
	out, err := b.service.ApproveUserRequest(ctx, principal(ctx), id, conditions, (*request.ApproveRequest)(body))
	return requestResult(out), b.responseError(ctx, "approveUserRequest", err)
}

func (b *ServiceBackend) DeclineUserRequest(ctx context.Context, id string, params gen.DeclineUserRequestParams, body *gen.DeclineRequest) (RequestResult, error) {
	conditions := request.WriteConditions{IdempotencyKey: params.IdempotencyKey, Matches: versionMatch(params.IfMatch, false)}
	out, err := b.service.DeclineUserRequest(ctx, principal(ctx), id, conditions, (*request.DeclineRequest)(body))
	return requestResult(out), b.responseError(ctx, "declineUserRequest", err)
}

func (b *ServiceBackend) WithdrawUserRequest(ctx context.Context, id string, params gen.WithdrawUserRequestParams) (RequestResult, error) {
	conditions := request.WriteConditions{IdempotencyKey: params.IdempotencyKey, Matches: versionMatch(params.IfMatch, false)}
	out, err := b.service.WithdrawUserRequest(ctx, principal(ctx), id, conditions)
	return requestResult(out), b.responseError(ctx, "withdrawUserRequest", err)
}

func (b *ServiceBackend) RetryUserRequest(ctx context.Context, id string, params gen.RetryUserRequestParams) (RequestResult, error) {
	conditions := request.WriteConditions{IdempotencyKey: params.IdempotencyKey, Matches: versionMatch(params.IfMatch, false)}
	out, err := b.service.RetryUserRequest(ctx, principal(ctx), id, conditions)
	return requestResult(out), b.responseError(ctx, "retryUserRequest", err)
}

func (b *ServiceBackend) ListUserRequests(ctx context.Context, params gen.ListUserRequestsParams) (gen.RequestPage, error) {
	out, err := b.service.ListUserRequests(ctx, principal(ctx), toListUserRequestsParams(params))
	return fromRequestPage(out), b.responseError(ctx, "listUserRequests", err)
}

func (b *ServiceBackend) GetMyRequestQuota(ctx context.Context) (gen.RequestQuotas, error) {
	out, err := b.service.GetMyRequestQuota(ctx, api.RequestMetaFrom(ctx).Principal)
	return fromRequestQuotas(out), b.responseError(ctx, "getMyRequestQuota", err)
}

func (b *ServiceBackend) GetUserRequestQuota(ctx context.Context, id string) (gen.RequestQuotas, error) {
	out, err := b.service.GetUserRequestQuota(ctx, api.RequestMetaFrom(ctx).Principal, id)
	return fromRequestQuotas(out), b.responseError(ctx, "getUserRequestQuota", err)
}

func (b *ServiceBackend) ListMyRequestSlots(ctx context.Context, kind string) (gen.RequestSlotList, error) {
	out, err := b.service.ListMyRequestSlots(ctx, api.RequestMetaFrom(ctx).Principal, kind)
	return fromRequestSlotList(out), b.responseError(ctx, "listMyRequestSlots", err)
}

func (b *ServiceBackend) ReadRequestQuotaSetting(ctx context.Context, target RequestQuotaTarget) (gen.ConfiguredRequestQuota, error) {
	out, err := b.service.ReadRequestQuotaSetting(ctx, principal(ctx), request.QuotaTarget(target))
	return fromConfiguredRequestQuota(out), b.scopeProblem(ctx, err)
}

func (b *ServiceBackend) WriteRequestQuotaSetting(ctx context.Context, target RequestQuotaTarget, setting *gen.RequestQuotaSetting) (gen.ConfiguredRequestQuota, error) {
	out, err := b.service.WriteRequestQuotaSetting(ctx, principal(ctx), request.QuotaTarget(target), (*request.RequestQuotaSetting)(setting))
	return fromConfiguredRequestQuota(out), b.scopeProblem(ctx, err)
}

func (b *ServiceBackend) ReadSlotRequestRights(ctx context.Context, id string) (gen.SlotRequestRights, error) {
	out, err := b.service.ReadSlotRequestRights(ctx, principal(ctx), id)
	return fromSlotRequestRights(out), b.scopeProblem(ctx, err)
}

func (b *ServiceBackend) WriteSlotRequestRights(ctx context.Context, id string, setting gen.SlotRequestRightsSetting) (gen.SlotRequestRights, error) {
	out, err := b.service.WriteSlotRequestRights(ctx, principal(ctx), id, toSlotRequestRightsSetting(setting))
	return fromSlotRequestRights(out), b.scopeProblem(ctx, err)
}

func (b *ServiceBackend) CreateIssue(ctx context.Context, params gen.CreateIssueParams, body gen.CreateIssue) (gen.Issue, error) {
	out, err := b.service.CreateIssue(ctx, principal(ctx), params.IdempotencyKey, toCreateIssue(body))
	return fromIssue(out), DomainProblem(err)
}

func (b *ServiceBackend) ListIssues(ctx context.Context, params gen.ListIssuesParams) (gen.IssuePage, error) {
	out, err := b.service.ListIssues(ctx, principal(ctx), toListIssuesParams(params))
	return fromIssuePage(out), DomainProblem(err)
}

func (b *ServiceBackend) GetIssue(ctx context.Context, raw string) (gen.Issue, error) {
	out, err := b.service.GetIssue(ctx, principal(ctx), raw)
	return fromIssue(out), DomainProblem(err)
}

func (b *ServiceBackend) ListIssueComments(ctx context.Context, raw string) (gen.IssueCommentList, error) {
	out, err := b.service.ListIssueComments(ctx, principal(ctx), raw)
	return fromIssueCommentList(out), DomainProblem(err)
}

func (b *ServiceBackend) CreateIssueComment(ctx context.Context, raw string, params gen.CreateIssueCommentParams, body gen.CreateIssueComment) (gen.IssueComment, error) {
	out, err := b.service.CreateIssueComment(ctx, principal(ctx), raw, params.IdempotencyKey, request.CreateIssueComment(body))
	return fromIssueComment(out), DomainProblem(err)
}

func (b *ServiceBackend) SetIssueStatus(ctx context.Context, raw string, key *gen.IdempotencyKey, resolve bool) (gen.Issue, error) {
	out, err := b.service.SetIssueStatus(ctx, principal(ctx), raw, key, resolve)
	return fromIssue(out), DomainProblem(err)
}

func (b *ServiceBackend) SearchRequestableTV(ctx context.Context, query string) (gen.TVDiscoveryResults, error) {
	candidates, err := b.service.SearchDiscovery(ctx, principal(ctx), access.KindTV, query)
	if err != nil {
		return gen.TVDiscoveryResults{}, b.responseError(ctx, "searchRequestableTV", err)
	}
	results := make([]gen.TVDiscoveryResult, 0, len(candidates))
	for _, candidate := range candidates {
		result := gen.TVDiscoveryResult{TmdbId: strconv.FormatInt(candidate.ID, 10), Title: candidate.Title}
		if candidate.Year > 0 {
			result.Year = &candidate.Year
		}
		results = append(results, result)
	}
	return gen.TVDiscoveryResults{Results: results}, nil
}

func (b *ServiceBackend) GetTVRequestTarget(ctx context.Context, id, slot string) (gen.TVRequestTarget, error) {
	result, err := b.service.ResolveDiscovery(ctx, principal(ctx), access.KindTV, id, slot)
	if err != nil {
		return gen.TVRequestTarget{}, b.responseError(ctx, "getTVRequestTarget", err)
	}
	out := gen.TVRequestTarget{TmdbId: result.ProviderID, SlotId: result.SlotID, Status: gen.TVRequestTargetStatus(result.Status)}
	if target := result.Target; target != nil {
		series := gen.TVRequestableSeries{EntityId: strconv.FormatInt(target.ID, 10), Title: target.Title, Year: target.Year, Seasons: make([]gen.TVRequestableSeason, 0, len(target.Children))}
		for _, season := range target.Children {
			series.Seasons = append(series.Seasons, gen.TVRequestableSeason{EntityId: strconv.FormatInt(season.ID, 10), Number: season.Number, Title: season.Title})
		}
		out.Target = &series
	}
	return out, nil
}
