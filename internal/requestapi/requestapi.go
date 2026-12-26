// Package requestapi serves the request operations alongside first-live. It is
// the API handler of cmd/bonnyread, and api/openapi.yaml publishes its document.
package requestapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	wire "github.com/gpdl49/bonnyread/internal/httpapi/stagedcontract"
	"github.com/gpdl49/bonnyread/internal/metadata"
)

// New is httpapi.New with the joined request contract (api/openapi/p1-staged.yaml):
// request lifecycle, quota reads, quota and slot-right policy, TV discovery,
// issues, and the request and issue events in the notification catalogs.
func New(core *app.App, publicOrigin string) (http.Handler, error) {
	return httpapi.NewWithContracts(app.StagedNotificationBackend{App: core}, publicOrigin, Contract(core))
}

// Contract binds every request operation to core.
func Contract(core *app.App) httpapi.Contract {
	return httpapi.Contract{Document: openapi.Staged, Register: func(b httpapi.Bindings) {
		strict := wire.NewStrictHandlerWithOptions(server{requests{core}, quotas{core}, policies{core}, discovery{core}, issues{core}}, nil,
			wire.StrictHTTPServerOptions{RequestErrorHandlerFunc: b.RequestError, ResponseErrorHandlerFunc: b.ResponseError})
		wire.HandlerWithOptions(strict, wire.StdHTTPServerOptions{BaseRouter: b.Router, ErrorHandlerFunc: b.RequestError})
	}}
}

// server is every request operation.
type server struct {
	requests
	quotas
	policies
	discovery
	issues
}

var _ wire.StrictServerInterface = server{}

// requests adapts the application operations to the request bindings.
type requests struct{ core *app.App }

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

func written(r app.RequestResult) wire.WrittenJSONResponse {
	return wire.WrittenJSONResponse{Body: *r.Body, Headers: wire.WrittenResponseHeaders{ETag: r.ETag, IdempotentReplayed: &r.Replayed}}
}

func (api requests) CreateUserRequest(ctx context.Context, req wire.CreateUserRequestRequestObject) (wire.CreateUserRequestResponseObject, error) {
	r, err := api.core.CreateUserRequest(ctx, req.Params, *req.Body)
	if err != nil {
		return nil, err
	}
	return wire.CreateUserRequest201JSONResponse{CreatedJSONResponse: wire.CreatedJSONResponse{Body: *r.Body, Headers: wire.CreatedResponseHeaders{
		ETag: r.ETag, IdempotentReplayed: &r.Replayed, Location: httpapi.MountPath(ctx) + "/api/v1/requests/" + r.Body.Id}}}, nil
}

func (api requests) ListUserRequests(ctx context.Context, req wire.ListUserRequestsRequestObject) (wire.ListUserRequestsResponseObject, error) {
	page, err := api.core.ListUserRequests(ctx, req.Params)
	return wire.ListUserRequests200JSONResponse(page), err
}

func (api requests) GetUserRequest(ctx context.Context, req wire.GetUserRequestRequestObject) (wire.GetUserRequestResponseObject, error) {
	r, err := api.core.GetUserRequest(ctx, req.Id, req.Params)
	switch {
	case err != nil:
		return nil, err
	case r.NotModified:
		return wire.GetUserRequest304Response{Headers: wire.GetUserRequest304ResponseHeaders{ETag: r.ETag}}, nil
	default:
		return wire.GetUserRequest200JSONResponse{Body: *r.Body, Headers: wire.GetUserRequest200ResponseHeaders{ETag: r.ETag}}, nil
	}
}

func (api requests) ApproveUserRequest(ctx context.Context, req wire.ApproveUserRequestRequestObject) (wire.ApproveUserRequestResponseObject, error) {
	r, err := api.core.ApproveUserRequest(ctx, req.Id, req.Params, req.Body)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return wire.ApproveUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) RetryUserRequest(ctx context.Context, req wire.RetryUserRequestRequestObject) (wire.RetryUserRequestResponseObject, error) {
	r, err := api.core.RetryUserRequest(ctx, req.Id, req.Params)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return wire.RetryUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) DeclineUserRequest(ctx context.Context, req wire.DeclineUserRequestRequestObject) (wire.DeclineUserRequestResponseObject, error) {
	r, err := api.core.DeclineUserRequest(ctx, req.Id, req.Params, req.Body)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return wire.DeclineUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

func (api requests) WithdrawUserRequest(ctx context.Context, req wire.WithdrawUserRequestRequestObject) (wire.WithdrawUserRequestResponseObject, error) {
	r, err := api.core.WithdrawUserRequest(ctx, req.Id, req.Params)
	if err != nil && r.ETag != "" {
		return versioned{ctx, r.ETag, err}, nil
	}
	if err != nil {
		return nil, err
	}
	return wire.WithdrawUserRequest200JSONResponse{WrittenJSONResponse: written(r)}, nil
}

// quotas adapts the quota reads.
type quotas struct{ core *app.App }

func (api quotas) GetMyRequestQuota(ctx context.Context, _ wire.GetMyRequestQuotaRequestObject) (wire.GetMyRequestQuotaResponseObject, error) {
	body, err := api.core.GetMyRequestQuota(ctx)
	if err != nil {
		return nil, err
	}
	return wire.GetMyRequestQuota200JSONResponse{QuotasJSONResponse: wire.QuotasJSONResponse(body)}, nil
}

func (api quotas) GetUserRequestQuota(ctx context.Context, req wire.GetUserRequestQuotaRequestObject) (wire.GetUserRequestQuotaResponseObject, error) {
	body, err := api.core.GetUserRequestQuota(ctx, req.Id.String())
	if err != nil {
		return nil, err
	}
	return wire.GetUserRequestQuota200JSONResponse{QuotasJSONResponse: wire.QuotasJSONResponse(body)}, nil
}

// discovery adapts the requester TV discovery reads.
type discovery struct{ core *app.App }

func (api discovery) SearchRequestableTV(ctx context.Context, req wire.SearchRequestableTVRequestObject) (wire.SearchRequestableTVResponseObject, error) {
	body, err := api.core.SearchRequestableTV(ctx, req.Params.Q)
	if err != nil {
		return nil, err
	}
	return wire.SearchRequestableTV200JSONResponse(body), nil
}

func (api discovery) GetTVRequestTarget(ctx context.Context, req wire.GetTVRequestTargetRequestObject) (wire.GetTVRequestTargetResponseObject, error) {
	body, err := api.core.GetTVRequestTarget(ctx, req.TmdbId, req.Params.SlotId)
	if err != nil {
		return nil, err
	}
	return wire.GetTVRequestTarget200JSONResponse(body), nil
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

func (api discovery) ListMovieDiscovery(ctx context.Context, req wire.ListMovieDiscoveryRequestObject) (wire.ListMovieDiscoveryResponseObject, error) {
	body, err := api.core.Discover(ctx, "listMovieDiscovery", app.DiscoveryQuery{Kind: metadata.Movie,
		List: metadata.DiscoverList(req.List), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.ListMovieDiscovery200JSONResponse(body), nil
}

func (api discovery) ListTVDiscovery(ctx context.Context, req wire.ListTVDiscoveryRequestObject) (wire.ListTVDiscoveryResponseObject, error) {
	body, err := api.core.Discover(ctx, "listTVDiscovery", app.DiscoveryQuery{Kind: metadata.Series,
		List: metadata.DiscoverList(req.List), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.ListTVDiscovery200JSONResponse(body), nil
}

func (api discovery) DiscoverMovies(ctx context.Context, req wire.DiscoverMoviesRequestObject) (wire.DiscoverMoviesResponseObject, error) {
	filter := metadata.DiscoverFilter{Genres: ids(req.Params.Genres), Keywords: ids(req.Params.Keywords),
		Companies: ids(req.Params.Companies), Year: year(req.Params.Year)}
	if req.Params.SortBy != nil {
		filter.SortBy = string(*req.Params.SortBy)
	}
	body, err := api.core.Discover(ctx, "discoverMovies", app.DiscoveryQuery{Kind: metadata.Movie, Filter: &filter, Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.DiscoverMovies200JSONResponse(body), nil
}

func (api discovery) DiscoverTV(ctx context.Context, req wire.DiscoverTVRequestObject) (wire.DiscoverTVResponseObject, error) {
	filter := metadata.DiscoverFilter{Genres: ids(req.Params.Genres), Keywords: ids(req.Params.Keywords),
		Networks: ids(req.Params.Networks), Year: year(req.Params.Year)}
	if req.Params.SortBy != nil {
		filter.SortBy = string(*req.Params.SortBy)
	}
	body, err := api.core.Discover(ctx, "discoverTV", app.DiscoveryQuery{Kind: metadata.Series, Filter: &filter, Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.DiscoverTV200JSONResponse(body), nil
}

func (api discovery) ListRelatedMovies(ctx context.Context, req wire.ListRelatedMoviesRequestObject) (wire.ListRelatedMoviesResponseObject, error) {
	body, err := api.core.Discover(ctx, "listRelatedMovies", app.DiscoveryQuery{Kind: metadata.Movie, Related: req.TmdbId,
		Relation: metadata.Relation(req.Relation), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.ListRelatedMovies200JSONResponse(body), nil
}

func (api discovery) ListRelatedTV(ctx context.Context, req wire.ListRelatedTVRequestObject) (wire.ListRelatedTVResponseObject, error) {
	body, err := api.core.Discover(ctx, "listRelatedTV", app.DiscoveryQuery{Kind: metadata.Series, Related: req.TmdbId,
		Relation: metadata.Relation(req.Relation), Page: page(req.Params.Page)})
	if err != nil {
		return nil, err
	}
	return wire.ListRelatedTV200JSONResponse(body), nil
}
