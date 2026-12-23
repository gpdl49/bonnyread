package requestapi

import (
	"context"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	wire "github.com/gpdl49/bonnyread/internal/httpapi/policycontract"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
)

func requestPolicyContract(core *app.App) httpapi.Contract {
	return httpapi.Contract{Document: openapi.RequestPolicy, Register: func(b httpapi.Bindings) {
		strict := wire.NewStrictHandlerWithOptions(policies{core}, nil, wire.StrictHTTPServerOptions{
			RequestErrorHandlerFunc: b.RequestError, ResponseErrorHandlerFunc: b.ResponseError,
		})
		wire.HandlerWithOptions(strict, wire.StdHTTPServerOptions{BaseRouter: b.Router, ErrorHandlerFunc: b.RequestError})
	}}
}

type policies struct{ core *app.App }

func (api policies) GetRequestQuotaDefault(ctx context.Context, req wire.GetRequestQuotaDefaultRequestObject) (wire.GetRequestQuotaDefaultResponseObject, error) {
	body, err := api.core.ReadRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)})
	return wire.GetRequestQuotaDefault200JSONResponse{ConfiguredQuotaResponseJSONResponse: wire.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) PutRequestQuotaDefault(ctx context.Context, req wire.PutRequestQuotaDefaultRequestObject) (wire.PutRequestQuotaDefaultResponseObject, error) {
	body, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)}, req.Body)
	return wire.PutRequestQuotaDefault200JSONResponse{ConfiguredQuotaResponseJSONResponse: wire.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) DeleteRequestQuotaDefault(ctx context.Context, req wire.DeleteRequestQuotaDefaultRequestObject) (wire.DeleteRequestQuotaDefaultResponseObject, error) {
	_, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)}, nil)
	return wire.DeleteRequestQuotaDefault204Response{}, err
}

func (api policies) GetUserQuotaOverride(ctx context.Context, req wire.GetUserQuotaOverrideRequestObject) (wire.GetUserQuotaOverrideResponseObject, error) {
	body, err := api.core.ReadRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true})
	return wire.GetUserQuotaOverride200JSONResponse{ConfiguredQuotaResponseJSONResponse: wire.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) PutUserQuotaOverride(ctx context.Context, req wire.PutUserQuotaOverrideRequestObject) (wire.PutUserQuotaOverrideResponseObject, error) {
	body, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true}, req.Body)
	return wire.PutUserQuotaOverride200JSONResponse{ConfiguredQuotaResponseJSONResponse: wire.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) DeleteUserQuotaOverride(ctx context.Context, req wire.DeleteUserQuotaOverrideRequestObject) (wire.DeleteUserQuotaOverrideResponseObject, error) {
	_, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true}, nil)
	return wire.DeleteUserQuotaOverride204Response{}, err
}

func (api policies) GetSlotRequestRights(ctx context.Context, req wire.GetSlotRequestRightsRequestObject) (wire.GetSlotRequestRightsResponseObject, error) {
	body, err := api.core.ReadSlotRequestRights(ctx, req.Id)
	return wire.GetSlotRequestRights200JSONResponse{SlotRequestRightsResponseJSONResponse: wire.SlotRequestRightsResponseJSONResponse(body)}, err
}

func (api policies) PutSlotRequestRights(ctx context.Context, req wire.PutSlotRequestRightsRequestObject) (wire.PutSlotRequestRightsResponseObject, error) {
	body, err := api.core.WriteSlotRequestRights(ctx, req.Id, *req.Body)
	return wire.PutSlotRequestRights200JSONResponse{SlotRequestRightsResponseJSONResponse: wire.SlotRequestRightsResponseJSONResponse(body)}, err
}
