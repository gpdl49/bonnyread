// Package requestadapter serves the request operations of the contract alongside
// the ones internal/api implements. It is the API handler of cmd/bonnyread.
package requestadapter

import (
	"context"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// New is httpapi.New with the request operations: request lifecycle, quota
// reads, quota and slot-right policy, discovery, issues, and the request and
// issue events in the notification catalogs.
func New(core httpapi.Backend, publicOrigin string, requestBackend RequestsBackend, quotaBackend QuotasBackend,
	policyBackend PoliciesBackend, discoveryBackend DiscoveryBackend, issueBackend IssuesBackend, notificationBackend StagedNotificationsBackend,
) (http.Handler, error) {
	return httpapi.NewWithOperations(core, publicOrigin, stagedNotifications{notificationBackend}, func(live httpapi.LiveOperations) gen.StrictServerInterface {
		return server{
			requests:       requests{requestBackend},
			quotas:         quotas{quotaBackend},
			policies:       policies{policyBackend},
			discovery:      discovery{discoveryBackend},
			issues:         issues{issueBackend},
			LiveOperations: live,
		}
	})
}

// server combines the two sets of operations. The generated interface checks
// at compile time that every operation has exactly one implementation.
type server struct {
	requests
	quotas
	policies
	discovery
	issues
	httpapi.LiveOperations
}

var _ gen.StrictServerInterface = server{}

// requests adapts the application operations to the request bindings.
type requests struct{ core RequestsBackend }

// versioned reports an error with the current version, which 412 carries.
type versioned struct {
	ctx  context.Context
	etag string
	err  error
}

func (v versioned) write(w http.ResponseWriter) error {
	w.Header().Set("ETag", v.etag)
	httpapi.WriteError(w, v.ctx, v.err)
	return nil
}
func (v versioned) VisitApproveUserRequestResponse(w http.ResponseWriter) error  { return v.write(w) }
func (v versioned) VisitDeclineUserRequestResponse(w http.ResponseWriter) error  { return v.write(w) }
func (v versioned) VisitRetryUserRequestResponse(w http.ResponseWriter) error    { return v.write(w) }
func (v versioned) VisitWithdrawUserRequestResponse(w http.ResponseWriter) error { return v.write(w) }

func written(r RequestResult) gen.WrittenJSONResponse {
	return gen.WrittenJSONResponse{Body: *r.Body, Headers: gen.WrittenResponseHeaders{ETag: r.ETag, IdempotentReplayed: &r.Replayed}}
}

func (api requests) CreateUserRequest(ctx context.Context, req gen.CreateUserRequestRequestObject) (gen.CreateUserRequestResponseObject, error) {
	r, err := api.core.CreateUserRequest(ctx, req.Params, *req.Body)
	if err != nil {
		return nil, err
	}
	return gen.CreateUserRequest201JSONResponse{UserRequestCreatedJSONResponse: gen.UserRequestCreatedJSONResponse{Body: *r.Body, Headers: gen.UserRequestCreatedResponseHeaders{
		ETag: r.ETag, IdempotentReplayed: &r.Replayed, Location: httpapi.MountPath(ctx) + "/api/v1/requests/" + r.Body.Id}}}, nil
}

func (api requests) ListUserRequests(ctx context.Context, req gen.ListUserRequestsRequestObject) (gen.ListUserRequestsResponseObject, error) {
	page, err := api.core.ListUserRequests(ctx, req.Params)
	return gen.ListUserRequests200JSONResponse(page), err
}

func (api requests) GetUserRequest(ctx context.Context, req gen.GetUserRequestRequestObject) (gen.GetUserRequestResponseObject, error) {
	r, err := api.core.GetUserRequest(ctx, req.Id, req.Params)
	switch {
	case err != nil:
		return nil, err
	case r.NotModified:
		return gen.GetUserRequest304Response{Headers: gen.GetUserRequest304ResponseHeaders{ETag: r.ETag}}, nil
	default:
		return gen.GetUserRequest200JSONResponse{Body: *r.Body, Headers: gen.GetUserRequest200ResponseHeaders{ETag: r.ETag}}, nil
	}
}

func (api requests) ApproveUserRequest(ctx context.Context, req gen.ApproveUserRequestRequestObject) (gen.ApproveUserRequestResponseObject, error) {
	r, err := api.core.ApproveUserRequest(ctx, req.Id, req.Params, req.Body)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return gen.ApproveUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) RetryUserRequest(ctx context.Context, req gen.RetryUserRequestRequestObject) (gen.RetryUserRequestResponseObject, error) {
	r, err := api.core.RetryUserRequest(ctx, req.Id, req.Params)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return gen.RetryUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) DeclineUserRequest(ctx context.Context, req gen.DeclineUserRequestRequestObject) (gen.DeclineUserRequestResponseObject, error) {
	r, err := api.core.DeclineUserRequest(ctx, req.Id, req.Params, req.Body)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return gen.DeclineUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) WithdrawUserRequest(ctx context.Context, req gen.WithdrawUserRequestRequestObject) (gen.WithdrawUserRequestResponseObject, error) {
	r, err := api.core.WithdrawUserRequest(ctx, req.Id, req.Params)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return gen.WithdrawUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

// quotas adapts the quota reads.
type quotas struct{ core QuotasBackend }

func (api quotas) GetMyRequestQuota(ctx context.Context, _ gen.GetMyRequestQuotaRequestObject) (gen.GetMyRequestQuotaResponseObject, error) {
	body, err := api.core.GetMyRequestQuota(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetMyRequestQuota200JSONResponse{QuotasJSONResponse: gen.QuotasJSONResponse(body)}, nil
}

func (api quotas) ListMyRequestSlots(ctx context.Context, req gen.ListMyRequestSlotsRequestObject) (gen.ListMyRequestSlotsResponseObject, error) {
	body, err := api.core.ListMyRequestSlots(ctx, string(req.Kind))
	if err != nil {
		return nil, err
	}
	return gen.ListMyRequestSlots200JSONResponse(body), nil
}

func (api quotas) GetUserRequestQuota(ctx context.Context, req gen.GetUserRequestQuotaRequestObject) (gen.GetUserRequestQuotaResponseObject, error) {
	body, err := api.core.GetUserRequestQuota(ctx, req.Id.String())
	if err != nil {
		return nil, err
	}
	return gen.GetUserRequestQuota200JSONResponse{QuotasJSONResponse: gen.QuotasJSONResponse(body)}, nil
}

// discovery adapts the requester TV discovery reads.
type discovery struct{ core DiscoveryBackend }

func (api discovery) SearchRequestableTV(ctx context.Context, req gen.SearchRequestableTVRequestObject) (gen.SearchRequestableTVResponseObject, error) {
	body, err := api.core.SearchRequestableTV(ctx, req.Params.Q)
	if err != nil {
		return nil, err
	}
	return gen.SearchRequestableTV200JSONResponse(body), nil
}

func (api discovery) GetTVRequestTarget(ctx context.Context, req gen.GetTVRequestTargetRequestObject) (gen.GetTVRequestTargetResponseObject, error) {
	body, err := api.core.GetTVRequestTarget(ctx, req.TmdbId, req.Params.SlotId)
	if err != nil {
		return nil, err
	}
	return gen.GetTVRequestTarget200JSONResponse(body), nil
}

func page(value *int) int {
	if value == nil {
		return 1
	}
	return *value
}

func ids(values *[]int) []int64 {
	if values == nil {
		return nil
	}
	out := make([]int64, len(*values))
	for i, value := range *values {
		out[i] = int64(value)
	}
	return out
}

func year(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func (api discovery) ListMovieDiscovery(ctx context.Context, req gen.ListMovieDiscoveryRequestObject) (gen.ListMovieDiscoveryResponseObject, error) {
	body, err := api.core.Discover(ctx, "listMovieDiscovery", DiscoveryQuery{Kind: metadata.Movie,
		List: metadata.DiscoverList(req.List), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.ListMovieDiscovery200JSONResponse(body), nil
}

func (api discovery) ListTVDiscovery(ctx context.Context, req gen.ListTVDiscoveryRequestObject) (gen.ListTVDiscoveryResponseObject, error) {
	body, err := api.core.Discover(ctx, "listTVDiscovery", DiscoveryQuery{Kind: metadata.Series,
		List: metadata.DiscoverList(req.List), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.ListTVDiscovery200JSONResponse(body), nil
}

func (api discovery) DiscoverMovies(ctx context.Context, req gen.DiscoverMoviesRequestObject) (gen.DiscoverMoviesResponseObject, error) {
	filter := metadata.DiscoverFilter{Genres: ids(req.Params.Genres), Keywords: ids(req.Params.Keywords),
		Companies: ids(req.Params.Companies), Year: year(req.Params.Year)}
	if req.Params.SortBy != nil {
		filter.SortBy = string(*req.Params.SortBy)
	}
	body, err := api.core.Discover(ctx, "discoverMovies", DiscoveryQuery{Kind: metadata.Movie, Filter: &filter, Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.DiscoverMovies200JSONResponse(body), nil
}

func (api discovery) DiscoverTV(ctx context.Context, req gen.DiscoverTVRequestObject) (gen.DiscoverTVResponseObject, error) {
	filter := metadata.DiscoverFilter{Genres: ids(req.Params.Genres), Keywords: ids(req.Params.Keywords),
		Networks: ids(req.Params.Networks), Year: year(req.Params.Year)}
	if req.Params.SortBy != nil {
		filter.SortBy = string(*req.Params.SortBy)
	}
	body, err := api.core.Discover(ctx, "discoverTV", DiscoveryQuery{Kind: metadata.Series, Filter: &filter, Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.DiscoverTV200JSONResponse(body), nil
}

func (api discovery) ListRelatedMovies(ctx context.Context, req gen.ListRelatedMoviesRequestObject) (gen.ListRelatedMoviesResponseObject, error) {
	body, err := api.core.Discover(ctx, "listRelatedMovies", DiscoveryQuery{Kind: metadata.Movie, Related: req.TmdbId,
		Relation: metadata.Relation(req.Relation), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.ListRelatedMovies200JSONResponse(body), nil
}

func (api discovery) ListRelatedTV(ctx context.Context, req gen.ListRelatedTVRequestObject) (gen.ListRelatedTVResponseObject, error) {
	body, err := api.core.Discover(ctx, "listRelatedTV", DiscoveryQuery{Kind: metadata.Series, Related: req.TmdbId,
		Relation: metadata.Relation(req.Relation), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return gen.ListRelatedTV200JSONResponse(body), nil
}
