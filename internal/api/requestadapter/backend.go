package requestadapter

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

type RequestsBackend interface {
	CreateUserRequest(ctx context.Context, params gen.CreateUserRequestParams, body gen.CreateUserRequest) (RequestResult, error)
	GetUserRequest(ctx context.Context, id string, params gen.GetUserRequestParams) (RequestResult, error)
	ApproveUserRequest(ctx context.Context, id string, params gen.ApproveUserRequestParams, body *gen.ApproveRequest) (RequestResult, error)
	DeclineUserRequest(ctx context.Context, id string, params gen.DeclineUserRequestParams, body *gen.DeclineRequest) (RequestResult, error)
	RetryUserRequest(ctx context.Context, id string, params gen.RetryUserRequestParams) (RequestResult, error)
	WithdrawUserRequest(ctx context.Context, id string, params gen.WithdrawUserRequestParams) (RequestResult, error)
	ListUserRequests(context.Context, gen.ListUserRequestsParams) (gen.RequestPage, error)
}

// RequestResult carries the version for 200, 304 and 412. Only successful
// resource responses have a body.
type RequestResult struct {
	Body        *gen.UserRequest
	ETag        string
	NotModified bool
	Replayed    bool
}

type QuotasBackend interface {
	GetMyRequestQuota(context.Context) (gen.RequestQuotas, error)
	ListMyRequestSlots(context.Context, string) (gen.RequestSlotList, error)
	GetUserRequestQuota(context.Context, string) (gen.RequestQuotas, error)
}

type PoliciesBackend interface {
	ReadRequestQuotaSetting(context.Context, RequestQuotaTarget) (gen.ConfiguredRequestQuota, error)
	WriteRequestQuotaSetting(context.Context, RequestQuotaTarget, *gen.RequestQuotaSetting) (gen.ConfiguredRequestQuota, error)
	ReadSlotRequestRights(context.Context, string) (gen.SlotRequestRights, error)
	WriteSlotRequestRights(context.Context, string, gen.SlotRequestRightsSetting) (gen.SlotRequestRights, error)
}

// RequestQuotaTarget identifies one setting. The subject is a user ID when
// ForUser is set, and a built-in role ID or "global" otherwise.
type RequestQuotaTarget struct {
	Subject string
	Kind    slotdefinition.MediaKind
	ForUser bool
}

type DiscoveryBackend interface {
	SearchRequestableTV(context.Context, string) (gen.TVDiscoveryResults, error)
	GetTVRequestTarget(context.Context, string, string) (gen.TVRequestTarget, error)
	Discover(context.Context, string, DiscoveryQuery) (gen.DiscoveryPage, error)
}

// DiscoveryQuery is one TMDb discovery read: a list, a filtered discover
// query, or titles related to Related. Kind is movie or series.
type DiscoveryQuery struct {
	Kind     metadata.EntityKind
	List     metadata.DiscoverList
	Filter   *metadata.DiscoverFilter
	Related  string // TMDb ID
	Relation metadata.Relation
	Page     int
}

type IssuesBackend interface {
	CreateIssue(context.Context, gen.CreateIssueParams, gen.CreateIssue) (gen.Issue, error)
	ListIssues(context.Context, gen.ListIssuesParams) (gen.IssuePage, error)
	GetIssue(context.Context, string) (gen.Issue, error)
	ListIssueComments(context.Context, string) (gen.IssueCommentList, error)
	CreateIssueComment(context.Context, string, gen.CreateIssueCommentParams, gen.CreateIssueComment) (gen.IssueComment, error)
	SetIssueStatus(context.Context, string, *gen.IdempotencyKey, bool) (gen.Issue, error)
}
