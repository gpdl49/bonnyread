// Package requestapi serves the staged request operations alongside first-live.
// Only the stagedrequests build of cmd/bonnyread uses this package.
package requestapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	wire "github.com/gpdl49/bonnyread/internal/httpapi/stagedcontract"
)

// New is httpapi.New with the joined staged contract (api/openapi/p1-staged.yaml):
// request lifecycle, quota reads, quota and slot-right policy, TV discovery,
// and the staged request types in the notification catalogs.
func New(core *app.App, publicOrigin string) (http.Handler, error) {
	return httpapi.NewWithContracts(stagedBackend{core}, publicOrigin, Contract(core))
}

// Contract binds every staged operation to core.
func Contract(core *app.App) httpapi.Contract {
	return httpapi.Contract{Document: openapi.Staged, Register: func(b httpapi.Bindings) {
		strict := wire.NewStrictHandlerWithOptions(server{requests{core}, quotas{core}, policies{core}, discovery{core}}, nil,
			wire.StrictHTTPServerOptions{RequestErrorHandlerFunc: b.RequestError, ResponseErrorHandlerFunc: b.ResponseError})
		wire.HandlerWithOptions(strict, wire.StdHTTPServerOptions{BaseRouter: b.Router, ErrorHandlerFunc: b.RequestError})
	}}
}

// server is every staged operation.
type server struct {
	requests
	quotas
	policies
	discovery
}

var _ wire.StrictServerInterface = server{}

// stagedBackend is the application with the staged notification catalogs.
// Every other operation, including template validation, is the published one.
type stagedBackend struct{ *app.App }

func (b stagedBackend) ListNotificationEventTypes(ctx context.Context) (gen.NotificationEventTypeList, error) {
	return b.ListStagedNotificationEventTypes(ctx)
}

func (b stagedBackend) ListNotificationTemplates(ctx context.Context) (gen.NotificationTemplateCatalog, error) {
	return b.ListStagedNotificationTemplates(ctx)
}

// requests adapts the application operations to the draft request bindings.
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
