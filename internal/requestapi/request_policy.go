package requestapi

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
)

// policies adapts the quota and slot-right administration.
type policies struct{ core *app.App }

func (api policies) GetRequestQuotaDefault(ctx context.Context, req gen.GetRequestQuotaDefaultRequestObject) (gen.GetRequestQuotaDefaultResponseObject, error) {
	body, err := api.core.ReadRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)})
	return gen.GetRequestQuotaDefault200JSONResponse{ConfiguredQuotaResponseJSONResponse: gen.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) PutRequestQuotaDefault(ctx context.Context, req gen.PutRequestQuotaDefaultRequestObject) (gen.PutRequestQuotaDefaultResponseObject, error) {
	body, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)}, req.Body)
	return gen.PutRequestQuotaDefault200JSONResponse{ConfiguredQuotaResponseJSONResponse: gen.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) DeleteRequestQuotaDefault(ctx context.Context, req gen.DeleteRequestQuotaDefaultRequestObject) (gen.DeleteRequestQuotaDefaultResponseObject, error) {
	_, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: string(req.Subject), Kind: slotdefinition.MediaKind(req.Kind)}, nil)
	return gen.DeleteRequestQuotaDefault204Response{}, err
}

func (api policies) GetUserQuotaOverride(ctx context.Context, req gen.GetUserQuotaOverrideRequestObject) (gen.GetUserQuotaOverrideResponseObject, error) {
	body, err := api.core.ReadRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true})
	return gen.GetUserQuotaOverride200JSONResponse{ConfiguredQuotaResponseJSONResponse: gen.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) PutUserQuotaOverride(ctx context.Context, req gen.PutUserQuotaOverrideRequestObject) (gen.PutUserQuotaOverrideResponseObject, error) {
	body, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true}, req.Body)
	return gen.PutUserQuotaOverride200JSONResponse{ConfiguredQuotaResponseJSONResponse: gen.ConfiguredQuotaResponseJSONResponse(body)}, err
}

func (api policies) DeleteUserQuotaOverride(ctx context.Context, req gen.DeleteUserQuotaOverrideRequestObject) (gen.DeleteUserQuotaOverrideResponseObject, error) {
	_, err := api.core.WriteRequestQuotaSetting(ctx, app.RequestQuotaTarget{Subject: req.Id.String(), Kind: slotdefinition.MediaKind(req.Kind), ForUser: true}, nil)
	return gen.DeleteUserQuotaOverride204Response{}, err
}

func (api policies) GetSlotRequestRights(ctx context.Context, req gen.GetSlotRequestRightsRequestObject) (gen.GetSlotRequestRightsResponseObject, error) {
	body, err := api.core.ReadSlotRequestRights(ctx, req.Id)
	return gen.GetSlotRequestRights200JSONResponse{SlotRequestRightsResponseJSONResponse: gen.SlotRequestRightsResponseJSONResponse(body)}, err
}

func (api policies) PutSlotRequestRights(ctx context.Context, req gen.PutSlotRequestRightsRequestObject) (gen.PutSlotRequestRightsResponseObject, error) {
	body, err := api.core.WriteSlotRequestRights(ctx, req.Id, *req.Body)
	return gen.PutSlotRequestRights200JSONResponse{SlotRequestRightsResponseJSONResponse: gen.SlotRequestRightsResponseJSONResponse(body)}, err
}
