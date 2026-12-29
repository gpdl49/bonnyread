package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
)

// RequestAPI adapts the application's request results for HTTP.
func (app *App) RequestAPI() requestapi.RequestsBackend {
	return requestAPI{app}
}

type requestAPI struct{ app *App }

func (b requestAPI) CreateUserRequest(ctx context.Context, params gen.CreateUserRequestParams, body gen.CreateUserRequest) (requestapi.RequestResult, error) {
	result, err := b.app.CreateUserRequest(ctx, params, body)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) GetUserRequest(ctx context.Context, id string, params gen.GetUserRequestParams) (requestapi.RequestResult, error) {
	result, err := b.app.GetUserRequest(ctx, id, params)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) ApproveUserRequest(ctx context.Context, id string, params gen.ApproveUserRequestParams, body *gen.ApproveRequest) (requestapi.RequestResult, error) {
	result, err := b.app.ApproveUserRequest(ctx, id, params, body)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) DeclineUserRequest(ctx context.Context, id string, params gen.DeclineUserRequestParams, body *gen.DeclineRequest) (requestapi.RequestResult, error) {
	result, err := b.app.DeclineUserRequest(ctx, id, params, body)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) RetryUserRequest(ctx context.Context, id string, params gen.RetryUserRequestParams) (requestapi.RequestResult, error) {
	result, err := b.app.RetryUserRequest(ctx, id, params)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) WithdrawUserRequest(ctx context.Context, id string, params gen.WithdrawUserRequestParams) (requestapi.RequestResult, error) {
	result, err := b.app.WithdrawUserRequest(ctx, id, params)
	return requestapi.RequestResult(result), err
}

func (b requestAPI) ListUserRequests(ctx context.Context, params gen.ListUserRequestsParams) (gen.RequestPage, error) {
	return b.app.ListUserRequests(ctx, params)
}
